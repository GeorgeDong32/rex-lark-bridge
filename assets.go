// Package assets is what the binary ships besides code: the agent skill, embedded at build time so the
// repository's `skill/` stays its only copy.
package assets

import _ "embed"

// SkillMD is `skill/SKILL.md`.
//
//go:embed skill/SKILL.md
var SkillMD string
