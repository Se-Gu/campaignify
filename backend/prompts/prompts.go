// Package prompts holds the versioned prompt files (architecture §7.4). A
// change to a prompt's meaning gets a new file and a new version, so every
// llm_generations row names the exact prompt it used.
package prompts

import _ "embed"

// Segment is the system prompt for segment rules.
//
//go:embed segment.v1.md
var Segment string

// SegmentVersion is recorded with every segment generation.
const SegmentVersion = "segment.v1"

// Content is the system prompt for campaign copy.
//
//go:embed content.v1.md
var Content string

// ContentVersion is recorded with every content generation.
const ContentVersion = "content.v1"
