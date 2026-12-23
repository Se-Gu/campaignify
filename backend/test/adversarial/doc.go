// Package adversarial attacks the system's trust boundaries and asserts the
// behaviour the docs and contracts promise: hostile model output, injection
// briefs, Unicode edge cases, garbage Retry-After headers, malformed HTTP
// bodies, and rules at their limits.
//
// Each test is written against docs/api.md and docs/architecture.md (§7.2,
// §7.3, §7.5, §8), never against what the code does today. A failing test is
// a finding: it is fixed in the owning package, not here. Where the docs are
// ambiguous the strictest reasonable reading is asserted and the test says so
// in a comment.
//
//	make test-go PKG=./test/adversarial/...
package adversarial
