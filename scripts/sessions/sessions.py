#!/usr/bin/env python3
"""Export Claude Code session transcripts into ai-sessions/ with private context
removed, and check files for private content before they are committed.

    sessions.py export --src <transcript dir> [--src ...] [--out ai-sessions/claude-code]
    sessions.py audit  --src <transcript dir>   # what a RAW transcript leaks (counts only)
    sessions.py preflight              # run by scripts/claude-isolated.sh
    sessions.py check                  # every file git would commit
    sessions.py check <file or dir> [...]
    sessions.py check --staged         # run by .githooks/pre-commit

The list of private terms lives OUTSIDE the repo, because the list itself is
private: default ~/.config/campaignify/private-terms.json, or set
CAMPAIGNIFY_PRIVATE_TERMS. Without it both commands refuse to run (fail closed).

    {"home_dir": "/Users/<name>", "terms": ["..."], "patterns": ["<regex>"],
     "allow_email_domains": ["..."]}

Output never contains a matched private value: findings report file, line and
rule id only. Python 3 standard library only.
"""
from __future__ import annotations

import argparse
import json
import os
import re
import subprocess
import sys
from pathlib import Path

CONFIG_ENV = "CAMPAIGNIFY_PRIVATE_TERMS"
DEFAULT_CONFIG = Path.home() / ".config" / "campaignify" / "private-terms.json"
MASK = "[redacted]"
CTX = "[redacted: environment context unrelated to this project]"

# ---------------------------------------------------------------------------
# Transcript policy. The jsonl format is internal to Claude Code and changes
# between versions, so every record type must be classified here; an unknown
# type stops the export until someone has looked at it.
# ---------------------------------------------------------------------------

# The conversation itself: kept, with term masking.
KEEP = {
    "user", "assistant", "last-prompt", "ai-title", "queue-operation",
    "tools-used", "call-started", "file-history-snapshot",
    "file-history-delta", "cost-state", "atis-latch", "mode",
}
# Raw API request copies (system prompt, tool definitions, duplicated
# messages): payload dropped, record kept as a stub.
STRIP_PAYLOAD = {"api-request", "api-request-blob", "api-request-shape"}
STUB_KEYS = {"type", "sessionId", "timestamp", "id", "hash", "shapeHash", "version"}
# Harness events, by subtype. compact_boundary marks a context compaction; its
# metadata lists the account's organisations, which are masked.
SYSTEM_KEEP = {"compact_boundary"}
# Kept as a record that it happened, content removed.
SYSTEM_REDACT_CONTENT = {"voice_call_talk"}
# Short harness notices (connector status, date changes, ...): they describe the
# environment, not this project, so the text is removed unread.
SYSTEM_NOTICE = {"informational"}
# Account identifiers.
IDENTITY_FIELDS = {
    "session-owner": ("accountUuid", "organizationUuid"),
    "api-request-route": ("credential",),
}
ATTACH_KEEP = {
    "date", "model", "auto_mode", "queued_command", "command_permissions",
    "remote_session_change", "deferred_tools_record", "total_tokens_reminder",
    "thinking_drop", "model_call",  # model_call: params, message uuids, usage; no content
    "task_status",  # this session's own subagent: id, status, summary of its work here
}
# Harness context describing the user's wider environment (system prompt,
# instruction files, tool/skill/agent/MCP listings, working directories).
ATTACH_REDACT = {
    "prompt_snapshot", "skill_listing", "mcp_instructions_delta",
    "deferred_tools_delta", "agent_listing_delta", "environment",
    "credential_org",
    # Text injected by a user-level hook (not defined in this repo).
    "hook_additional_context",
    # Harness nudge to post a progress note; generic text, redacted anyway.
    "silent_turn_reminder",
}
# Kept only for files and skills inside the repo (or bundled with Claude Code).
ATTACH_SPECIAL = {"instructions", "session_context", "compact_file_reference", "invoked_skills",
                  "edited_text_file"}

# MCP connector tools read account-level data (mail, drive, the user's other
# artifacts, ...). Their results are dropped unless the tool is needed for this
# project, and any other connector tool name is masked.
MCP_SERVER_ALLOW = ("claude-artifacts", "claude-vscode")
MCP_RESULT_ALLOW = {
    "mcp__claude-artifacts__read_artifact",
    "mcp__claude-artifacts__get_artifact",
    "mcp__claude-vscode__getDiagnostics",
}
MCP_TOOL_ID = re.compile(
    r"mcp__(?!(?:%s)__)[A-Za-z0-9\-]+(?:_[A-Za-z0-9\-]+)*__[A-Za-z0-9_\-]+"
    % "|".join(map(re.escape, MCP_SERVER_ALLOW)), re.I)
MCP_RESULT = "[redacted: result of an account-level connector tool; data outside this project]"

# Harness reminder blocks that carry environment context. Split literals so
# this file does not trip its own check.
ORG_TAG = "organization" + "Instructions"
ORG_BLOCK = re.compile(rf"<{ORG_TAG}>.*?</{ORG_TAG}>", re.S)
SIGNATURES = [
    "Contents of " + "/",
    f"<{ORG_TAG}>",          # flagged only when not followed by a redaction marker
    "# user" + "Email",
    "Additional working " + "directories:",
    "The following MCP servers " + "require authentication",
    "The following deferred tools " + "are now available",
    "The following skills are " + "available for use",
    "Available agent " + "types for the Agent tool",
    "# MCP Server " + "Instructions",
]
REMINDER = re.compile(r"<system-reminder>(.*?)</system-reminder>", re.S)

SECRET_PATTERNS = {
    "anthropic-key": r"sk-ant-[A-Za-z0-9_\-]{20,}",
    "aws-access-key": r"AKIA[0-9A-Z]{16}",
    "private-key": r"-----BEGIN [A-Z ]*PRIVATE KEY-----",
    "github-token": r"gh[pousr]_[A-Za-z0-9]{30,}",
    "slack-token": r"xox[abprs]-[A-Za-z0-9-]{10,}",
    "google-api-key": r"AIza[0-9A-Za-z_\-]{35}",
}
EMAIL = re.compile(r"[A-Za-z0-9._%+\-]+@([A-Za-z0-9\-]+\.)+[A-Za-z]{2,}")
# Public domains that legitimately appear in fetched docs and commit trailers.
DEFAULT_EMAIL_DOMAINS = {"anthropic.com", "example.com", "example.org", "example.net",
                         "github.com", "insiderone.com"}
# RFC 2606 reserved TLDs: never real addresses, so test fixtures may use them.
RESERVED_TLDS = {"test", "example", "invalid", "localhost"}
EMAIL_MASK = "[redacted-email]"


def email_allowed(address: str, allowed: set[str]) -> bool:
    domain = address.rsplit("@", 1)[1].lower()
    return (domain.rsplit(".", 1)[-1] in RESERVED_TLDS
            or any(domain == d or domain.endswith("." + d) for d in allowed))


class Fail(Exception):
    pass


def load_config() -> dict:
    path = Path(os.environ.get(CONFIG_ENV, DEFAULT_CONFIG)).expanduser()
    if not path.is_file():
        raise Fail(f"private terms file not found: {path} (set {CONFIG_ENV}); refusing to run")
    cfg = json.loads(path.read_text(encoding="utf-8"))
    if not cfg.get("terms") or not cfg.get("home_dir"):
        raise Fail(f"{path} must define home_dir and a non-empty terms list")
    return cfg


class Masker:
    def __init__(self, cfg: dict):
        home = cfg["home_dir"].rstrip("/")
        self.allowed = DEFAULT_EMAIL_DOMAINS | set(cfg.get("allow_email_domains", []))
        self.rules: list[tuple[re.Pattern, str]] = [
            (re.compile(re.escape(home)), "~"),
            (re.compile(re.escape(home.replace("/", "-"))), "-Users-user"),
        ]
        for term in sorted(cfg["terms"], key=len, reverse=True):
            self.rules.append((re.compile(re.escape(term), re.I), MASK))
        for pat in cfg.get("patterns", []):
            self.rules.append((re.compile(pat, re.I), MASK))

    def text(self, s: str) -> str:
        s = ORG_BLOCK.sub(f"<{ORG_TAG}>{CTX}</{ORG_TAG}>", s)
        s = REMINDER.sub(self._reminder, s)
        s = MCP_TOOL_ID.sub("[redacted-tool]", s)
        s = EMAIL.sub(lambda m: m.group(0) if email_allowed(m.group(0), self.allowed) else EMAIL_MASK, s)
        for rx, repl in self.rules:
            s = rx.sub(repl, s)
        return s

    @staticmethod
    def _reminder(m: re.Match) -> str:
        body = m.group(1)
        if any(sig in body for sig in SIGNATURES):
            return f"<system-reminder>{CTX}</system-reminder>"
        return m.group(0)

    def value(self, v):
        if isinstance(v, str):
            return self.text(v)
        if isinstance(v, list):
            return [self.value(x) for x in v]
        if isinstance(v, dict):
            return {self.text(k): self.value(x) for k, x in v.items()}
        return v


# Images. Text masking cannot see inside a picture, so pictures are dropped by
# default: a pasted screenshot can show the rest of the user's screen (other
# tabs, bookmarks, windows). Kept only: an image the Read tool opened from a
# file inside the repo or a session scratchpad, which is where the headless
# container browser saves its screenshots of this app.
IMG_MASK = "[image removed: pictures are not exported unless they are screenshots of this app]"


def image_allowed(tool: tuple[str, str], repo: Path) -> bool:
    name, path = tool
    return name == "Read" and bool(path) and (_inside(path, repo) or "/scratchpad/" in path)


def _is_image(v) -> bool:
    return isinstance(v, dict) and (v.get("type") == "image" or "base64" in v)


def _strip_images(v):
    """Replace every image block, and every dict carrying base64 data, below v."""
    if _is_image(v):
        return {"type": "text", "text": IMG_MASK}
    if isinstance(v, list):
        return [_strip_images(x) for x in v]
    if isinstance(v, dict):
        return {k: _strip_images(x) for k, x in v.items()}
    return v


def redact_entry(e: dict, repo: Path, tools: dict[str, tuple[str, str]]) -> dict:
    """tools maps tool_use id -> (tool name, file_path); filled as the file is read."""
    t = e.get("type")
    if t in KEEP:
        blocks = (e.get("message") or {}).get("content")
        keep_images = False
        if isinstance(blocks, list):
            for b in blocks:
                if not isinstance(b, dict):
                    continue
                if b.get("type") == "tool_use":
                    path = (b.get("input") or {}).get("file_path", "") if isinstance(b.get("input"), dict) else ""
                    tools[b.get("id")] = (b.get("name", ""), str(path))
                elif b.get("type") == "tool_result":
                    tool = tools.get(b.get("tool_use_id"), ("", ""))
                    if _connector(tool[0]):
                        b["content"] = MCP_RESULT
                        if "toolUseResult" in e:
                            e["toolUseResult"] = MCP_RESULT
                    elif image_allowed(tool, repo):
                        keep_images = True
        if not keep_images:
            e = _strip_images(e)
        return e
    if t in STRIP_PAYLOAD:
        stub = {k: v for k, v in e.items() if k in STUB_KEYS}
        stub["redacted"] = "raw API request payload (system prompt, tool definitions, duplicated messages)"
        return stub
    if t == "system":
        st = e.get("subtype")
        if st in SYSTEM_REDACT_CONTENT:
            e["content"] = "[redacted: voice call record; speech recognition can pick up other voices and background talk. The user's instructions are in the user messages.]"
            return e
        if st in SYSTEM_NOTICE:
            e["content"] = CTX
            return e
        if st == "api_error":
            # A retried API call; the details carry account rate-limit data.
            e["error"] = {"redacted": "API error details"}
            return e
        if st not in SYSTEM_KEEP:
            raise Fail(f"unclassified system subtype {st!r}: review it and add it to the policy in sessions.py")
        meta = e.get("compactMetadata") or {}
        if meta.get("preCompactOrganizations"):
            meta["preCompactOrganizations"] = [MASK]
        return e
    if t in IDENTITY_FIELDS:
        for f in IDENTITY_FIELDS[t]:
            if f in e:
                e[f] = MASK
        return e
    if t == "attachment":
        a = e.get("attachment") or {}
        at = a.get("type")
        if at in ATTACH_KEEP:
            if at == "deferred_tools_record" and "entries" in a:
                a["entries"] = [MASK] if a["entries"] else []
            return e
        if at in ATTACH_REDACT:
            e["attachment"] = {"type": at, "redacted": CTX}
            if "rendered" in e:
                e["rendered"] = [{"content": CTX}]
            return e
        if at == "instructions":
            kept = []
            for f in a.get("files", []):
                p = f.get("path") if isinstance(f, dict) else None
                if p and _inside(p, repo):
                    kept.append(f)
                else:
                    kept.append({"redacted": "instruction file outside this project"})
            a["files"] = kept
            if "rendered" in e:
                e["rendered"] = [{"content": "[redacted: rendered instruction files; this project's own rules are in .claude/rules/]"}]
            return e
        if at == "compact_file_reference":
            if not _inside(a.get("filename", ""), repo):
                a["filename"] = a["displayPath"] = "[redacted: file outside this project]"
            return e
        if at == "edited_text_file":
            # A note that a file read earlier changed on disk, with a snippet.
            if not _inside(a.get("filename", ""), repo):
                e["attachment"] = {"type": at, "filename": "[redacted: file outside this project]",
                                   "snippet": "[redacted]"}
                if "rendered" in e:
                    e["rendered"] = [{"content": "[redacted: file outside this project]"}]
            return e
        if at == "invoked_skills":
            own = lambda s: str(s.get("path", "")).startswith("bundled:") or _inside(str(s.get("path", "")), repo)
            if not all(own(s) for s in a.get("skills", [])):
                a["skills"] = [s if own(s) else {"redacted": "user-level skill outside this project"}
                               for s in a.get("skills", [])]
                if "rendered" in e:
                    e["rendered"] = [{"content": CTX}]
            return e
        if at == "session_context":
            ctx = a.get("context") or {}
            if "userEmail" in ctx:
                ctx["userEmail"] = MASK
            if "rendered" in e:
                e["rendered"] = [{"content": CTX}]
            return e
        raise Fail(f"unclassified attachment type {at!r}: review it and add it to the policy in sessions.py")
    raise Fail(f"unclassified record type {t!r}: review it and add it to the policy in sessions.py")


def _connector(name: str) -> bool:
    return name.startswith("mcp__") and name not in MCP_RESULT_ALLOW


def _inside(path: str, repo: Path) -> bool:
    try:
        return Path(os.path.realpath(path)).is_relative_to(repo)
    except (OSError, ValueError):
        return False


# Files stored next to a transcript (<session-id>/subagents/, tool-results/,
# subagents/model-calls/, ...), classified by suffix. Unknown suffixes stop the export.
JSONL_SUFFIXES = {".jsonl", ".record"}   # JSON lines: the record policy applies
TEXT_SUFFIXES = {".json", ".txt"}        # subagent meta, spilled tool output: masked as text


def _side_files(src: Path, sid: str) -> list[Path]:
    return sorted(p for p in (src / sid).rglob("*") if p.is_file())


def export(args) -> int:
    masker = Masker(load_config())
    repo = Path(os.path.realpath(args.repo))
    out = Path(args.out)
    written = 0
    for src in map(Path, args.src):
        if not src.is_dir():
            raise Fail(f"not a directory: {src}")
        for session in sorted(src.glob("*.jsonl")):
            sid = session.stem
            _export_jsonl(session, out / session.name, masker, repo)
            written += 1
            for sub in _side_files(src, sid):
                rel = sub.relative_to(src / sid)
                dest = out / sid / masker.text(str(rel))
                if sub.suffix in JSONL_SUFFIXES:
                    _export_jsonl(sub, dest, masker, repo)
                elif sub.suffix in TEXT_SUFFIXES:
                    dest.parent.mkdir(parents=True, exist_ok=True)
                    dest.write_text(masker.text(sub.read_text(encoding="utf-8", errors="replace")), encoding="utf-8")
                else:
                    raise Fail(f"{sid}/{rel.parent}/*{sub.suffix}: unclassified file kind; review it and add it to the policy in sessions.py")
                written += 1
    print(f"exported {written} file(s) to {out}")
    return check_paths([out], masker_cfg=None)


def _export_jsonl(src: Path, dest: Path, masker: Masker, repo: Path) -> None:
    lines, tools = [], {}
    with src.open(encoding="utf-8") as f:
        for n, line in enumerate(f, 1):
            if not line.strip():
                continue
            try:
                entry = redact_entry(json.loads(line), repo, tools)
            except Fail as ex:
                raise Fail(f"{src.name}:{n}: {ex}") from None
            lines.append(json.dumps(masker.value(entry), ensure_ascii=False, separators=(",", ":")))
    dest.parent.mkdir(parents=True, exist_ok=True)
    dest.write_text("\n".join(lines) + "\n", encoding="utf-8")


# ---------------------------------------------------------------------------
# Checks. Terms, the home dir and secrets apply to every file; transcript-only
# checks (harness signatures, unknown e-mail addresses) apply under ai-sessions/.
# ---------------------------------------------------------------------------

def findings(name: str, text: str, cfg: dict) -> list[str]:
    out = []
    home = cfg["home_dir"].rstrip("/")
    rules = [(f"term#{i}", re.compile(re.escape(t), re.I)) for i, t in enumerate(cfg["terms"])]
    rules += [(f"pattern#{i}", re.compile(p, re.I)) for i, p in enumerate(cfg.get("patterns", []))]
    rules += [("home-dir", re.compile(re.escape(home)))]
    rules += [(f"secret:{k}", re.compile(p)) for k, p in SECRET_PATTERNS.items()]
    transcript = "ai-sessions/" in name.replace(os.sep, "/")
    allowed = DEFAULT_EMAIL_DOMAINS | set(cfg.get("allow_email_domains", []))
    for n, line in enumerate(text.splitlines(), 1):
        variants = [line]
        if transcript and line.lstrip().startswith("{"):
            try:  # decoded form catches \uXXXX-escaped text
                variants.append(json.dumps(json.loads(line), ensure_ascii=False))
            except ValueError:
                pass
        for rid, rx in rules:
            if any(rx.search(v) for v in variants):
                out.append(f"{name}:{n}: {rid}")
        if transcript:
            for i, sig in enumerate(SIGNATURES):
                for v in variants:
                    rest = v.split(sig)[1:]
                    if any(not r.startswith("[redacted") for r in rest):
                        out.append(f"{name}:{n}: harness-context#{i}")
                        break
            if any(MCP_TOOL_ID.search(v) for v in variants):
                out.append(f"{name}:{n}: connector tool name")
            for m in EMAIL.finditer(line):
                if not email_allowed(m.group(0), allowed):
                    out.append(f"{name}:{n}: e-mail address (domain not allowlisted)")
    return out


def image_findings(name: str, text: str, repo: Path, home: str) -> list[str]:
    """Transcripts only: every image must sit in a tool result that image_allowed accepts.
    Exported paths show the home directory as "~"; it is expanded back here."""
    out, tools = [], {}
    for n, line in enumerate(text.splitlines(), 1):
        try:
            e = json.loads(line)
        except ValueError:
            continue
        if not isinstance(e, dict):
            continue
        ok = False
        blocks = (e.get("message") or {}).get("content") if isinstance(e.get("message"), dict) else None
        if isinstance(blocks, list):
            for b in blocks:
                if isinstance(b, dict) and b.get("type") == "tool_use":
                    inp = b.get("input") if isinstance(b.get("input"), dict) else {}
                    path = str(inp.get("file_path", ""))
                    if path.startswith("~/"):
                        path = home.rstrip("/") + path[1:]
                    tools[b.get("id")] = (b.get("name", ""), path)
                elif isinstance(b, dict) and b.get("type") == "tool_result":
                    ok = ok or image_allowed(tools.get(b.get("tool_use_id"), ("", "")), repo)
        if not ok and _strip_images(e) != e:
            out.append(f"{name}:{n}: image outside an allowed tool result")
    return out


def check_paths(paths, masker_cfg=None) -> int:
    cfg = masker_cfg or load_config()
    repo = Path(os.path.realpath("."))
    problems = []
    for p in map(Path, paths):
        files = [p] if p.is_file() else [f for f in sorted(p.rglob("*")) if f.is_file()]
        for f in files:
            text = f.read_text(encoding="utf-8", errors="replace")
            problems += findings(str(f), text, cfg)
            if "ai-sessions/" in str(f).replace(os.sep, "/") and f.suffix in JSONL_SUFFIXES:
                problems += image_findings(str(f), text, repo, cfg["home_dir"])
    return _report(problems)


def check_repo() -> int:
    """Every file git would commit: tracked plus untracked, minus ignored."""
    names = subprocess.run(
        ["git", "ls-files", "--cached", "--others", "--exclude-standard", "-z"],
        check=True, capture_output=True).stdout.decode().split("\0")
    return check_paths([n for n in names if n and Path(n).is_file()])


def check_staged() -> int:
    cfg = load_config()
    names = subprocess.run(
        ["git", "diff", "--cached", "--name-only", "--diff-filter=ACMR", "-z"],
        check=True, capture_output=True).stdout.decode().split("\0")
    problems = []
    for name in filter(None, names):
        blob = subprocess.run(["git", "show", f":{name}"], check=True, capture_output=True).stdout
        text = blob.decode("utf-8", errors="replace")
        problems += findings(name, text, cfg)
        if name.startswith("ai-sessions/") and Path(name).suffix in JSONL_SUFFIXES:
            problems += image_findings(name, text, Path(os.path.realpath(".")), cfg["home_dir"])
    return _report(problems)


def _report(problems: list[str]) -> int:
    if problems:
        print(f"PRIVATE CONTENT CHECK FAILED: {len(problems)} finding(s). Values are not printed; "
              "inspect the locations in your editor, not in an AI session.", file=sys.stderr)
        for p in problems[:200]:
            print("  " + p, file=sys.stderr)
        return 1
    print("private content check: clean")
    return 0


def audit(args) -> int:
    """Report what private context a RAW transcript contains (counts only).

    Used to prove that sessions started in the isolated setup are clean at the
    source. The home directory in paths is unavoidable on this machine and is
    excluded here; export masks it.
    """
    cfg = load_config()
    home = cfg["home_dir"].rstrip("/")
    repo = Path(os.path.realpath(args.repo))
    terms = [re.compile(re.escape(t), re.I) for t in cfg["terms"]]
    leaks = 0
    for src in map(Path, args.src):
        sessions = sorted(src.glob("*.jsonl"))
        side = [p for s in sessions for p in _side_files(src, s.stem) if p.suffix in JSONL_SUFFIXES]
        for f in sessions + side:
            found: dict[str, int] = {}
            def add(k, n=1):
                found[k] = found.get(k, 0) + n
            with f.open(encoding="utf-8") as fh:
                for line in fh:
                    e = json.loads(line)
                    a = e.get("attachment") or {}
                    at = a.get("type") if e.get("type") == "attachment" else None
                    if at == "instructions":
                        out = [x for x in a.get("files", []) if not _inside(x.get("path", ""), repo)]
                        if out:
                            add("instruction files from outside the repo", len(out))
                    if at == "environment":
                        dirs = (a.get("snapshot") or {}).get("additionalWorkingDirectories") or []
                        if dirs:
                            add("additional working directories", len(dirs))
                    if at == "session_context" and (a.get("context") or {}).get("userEmail"):
                        add("account e-mail block")
                    text = line.replace(home, "~").replace(home.replace("/", "-"), "-Users-user")
                    if f"<{ORG_TAG}>" in text:
                        add("organization instructions")
                    for i, rx in enumerate(terms):
                        n = len(rx.findall(text))
                        if n:
                            add(f"private term #{i}", n)
                    n = len(MCP_TOOL_ID.findall(text))
                    if n:
                        add("connector tool names", n)
            leaks += bool(found)
            label = f"{src.name}/{f.relative_to(src)}"
            print(f"{'CLEAN' if not found else 'LEAKS'}  {label}")
            for k, n in sorted(found.items()):
                print(f"         {k}: {n}")
    print("source audit: " + ("all clean" if not leaks else f"{leaks} transcript(s) carry private context"))
    return 1 if leaks else 0


def preflight(args) -> int:
    """Refuse to start Claude Code unless the session will be isolated."""
    import fnmatch
    repo = Path(os.path.realpath(args.repo))
    problems = []
    cfg_dir = os.environ.get("CLAUDE_CONFIG_DIR", "")
    if not cfg_dir or Path(cfg_dir).expanduser().resolve() == (Path.home() / ".claude").resolve():
        problems.append("CLAUDE_CONFIG_DIR must point to a dedicated directory, not ~/.claude")
    if os.environ.get("ENABLE_CLAUDEAI_MCP_SERVERS", "").lower() != "false":
        problems.append("ENABLE_CLAUDEAI_MCP_SERVERS must be false")
    local = repo / ".claude" / "settings.local.json"
    excludes = json.loads(local.read_text())["claudeMdExcludes"] if local.is_file() else []
    candidates = []
    for d in repo.parents:
        candidates += [d / "CLAUDE.md", d / "CLAUDE.local.md", d / ".claude" / "CLAUDE.md"]
    if cfg_dir:
        candidates.append(Path(cfg_dir).expanduser() / "CLAUDE.md")
    for c in candidates:
        if c.is_file() and not any(fnmatch.fnmatch(str(c), pat) for pat in excludes):
            problems.append(f"instruction file outside the repo is not in claudeMdExcludes: {c}")
    if cfg_dir:
        for sub in ("skills", "plugins", "rules"):
            p = Path(cfg_dir).expanduser() / sub
            if p.is_dir() and any(p.iterdir()):
                problems.append(f"{p} is not empty: user-level {sub} would load")
    if problems:
        print("isolation preflight FAILED:", file=sys.stderr)
        for p in problems:
            print("  - " + p, file=sys.stderr)
        return 1
    print("isolation preflight: ok")
    return 0


def main() -> int:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    sub = ap.add_subparsers(dest="cmd", required=True)
    ex = sub.add_parser("export", help="redact transcripts into ai-sessions/")
    ex.add_argument("--src", action="append", required=True, help="Claude Code project transcript dir")
    ex.add_argument("--out", default="ai-sessions/claude-code")
    ex.add_argument("--repo", default=".", help="repo root; instruction files inside it are kept")
    au = sub.add_parser("audit", help="report private context in RAW transcripts (counts only)")
    au.add_argument("--src", action="append", required=True, help="Claude Code project transcript dir")
    au.add_argument("--repo", default=".")
    pf = sub.add_parser("preflight", help="verify the environment isolates a new Claude Code session")
    pf.add_argument("--repo", default=".")
    ck = sub.add_parser("check", help="scan files for private content")
    ck.add_argument("paths", nargs="*")
    ck.add_argument("--staged", action="store_true", help="scan the git index (pre-commit)")
    args = ap.parse_args()
    try:
        if args.cmd == "export":
            return export(args)
        if args.cmd == "audit":
            return audit(args)
        if args.cmd == "preflight":
            return preflight(args)
        if args.staged:
            return check_staged()
        if not args.paths:
            return check_repo()
        return check_paths(args.paths)
    except Fail as ex:
        print(f"error: {ex}", file=sys.stderr)
        return 2


if __name__ == "__main__":
    sys.exit(main())
