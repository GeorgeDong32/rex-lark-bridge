// Package jstext holds what the Bun version got from JavaScript itself: the whitespace `\s` matched and
// `trim` removed, so text handled the same way comes out the same way.
package jstext

import "strings"

// SpaceClass is a regular-expression character class for what JavaScript's `\s` matches: ECMAScript's
// WhiteSpace and LineTerminator, not only ASCII's.
const SpaceClass = `[\t\n\v\f\r \x{00a0}\x{1680}\x{2000}-\x{200a}\x{2028}\x{2029}\x{202f}\x{205f}\x{3000}\x{feff}]`

// SpaceRun matches one run of it.
const SpaceRun = SpaceClass + `+`

// Chars is the same set as a string, for trimming.
const Chars = "\t\n\v\f\r \u00a0\u1680\u2000\u2001\u2002\u2003\u2004\u2005\u2006\u2007\u2008\u2009\u200a\u2028\u2029\u202f\u205f\u3000\ufeff"

func IsSpace(r rune) bool { return strings.ContainsRune(Chars, r) }

// Trim is JavaScript's `String.prototype.trim`.
func Trim(s string) string { return strings.Trim(s, Chars) }
