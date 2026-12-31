package bridge

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"unicode"
)

func FuzzParseSendRequestShape(f *testing.F) {
	f.Add([]byte(`{"text":"hi","chatId":"oc_a"}`))
	f.Add([]byte(`{"text":"hi","blockId":"block:w1.2"}`))
	f.Add([]byte(`{"text":"hi"}`))
	f.Add([]byte(`{"text":"hi","chatId":"oc_a","blockId":"block:w1.2"}`))
	f.Add([]byte(`{"text":"","chatId":"oc_a","files":["/tmp/notes.txt"]}`))
	f.Add([]byte(`{"text":"hi","chatId":"oc_a","profile":"rex","kind":"notify","to":"home"}`))
	f.Add([]byte(`{"text":"hi","chatId":"oc_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}`))
	f.Add([]byte(`{text: hi}`))
	f.Add([]byte(`[]`))
	f.Add([]byte(`null`))
	f.Add([]byte(`{"text":123,"chatId":"oc_a"}`))
	f.Add([]byte(`{"text":"hi","files":"not-an-array","chatId":"oc_a"}`))
	f.Add([]byte(`{"text":"hi","chatId":"oc_a","profile":42}`))
	f.Add([]byte(``))
	f.Fuzz(func(t *testing.T, body []byte) {
		req, reason := ParseSendRequest(body)
		if reason == "" && req.Text == "" && len(req.Files) == 0 {
			t.Fatalf("accepted a request with neither text nor files: %s", body)
		}
	})
}

func FuzzSocketBodyLimit(f *testing.F) {
	f.Add([]byte(`{"text":"hi","chatId":"oc_a"}`))
	f.Add([]byte(`not json`))
	f.Add([]byte(``))
	f.Add([]byte(strings.Repeat("x", 4096)))
	f.Fuzz(func(t *testing.T, body []byte) {
		probe := func(b []byte) (bool, int) {
			r := httptest.NewRequest(http.MethodPost, "/v1/send", bytes.NewReader(b))
			w := httptest.NewRecorder()
			_, ok := readJSONBody(w, r)
			return ok, w.Code
		}
		over := body
		if len(body) <= MaxBodyBytes {
			over = append(append([]byte(nil), body...), make([]byte, MaxBodyBytes+1-len(body))...)
		}
		if ok, code := probe(over); ok || code != http.StatusRequestEntityTooLarge {
			t.Fatalf("a body of %d bytes was not refused: ok=%v code=%d", len(over), ok, code)
		}
		if len(body) <= MaxBodyBytes {
			ok, code := probe(body)
			if ok != json.Valid(body) || (ok && code != http.StatusOK) {
				t.Fatalf("len=%d valid=%v: ok=%v code=%d", len(body), json.Valid(body), ok, code)
			}
		}
	})
}

func FuzzRedactCodesMasksLiveBindCodes(f *testing.F) {
	add := func(code, text string) { f.Add(text, codeSeed(code)) }
	add("K7Q2XF", "bind K7Q2XF / k7q2xf / K7Q2-XF / k7---q2xf / ok 7 q 2 x f")
	add("K7Q2XF", "k    7q2xf stays, k7_q2 xf goes")
	add("AB12CD", "a-b-1-2-c-d and Ab12Cd and AB12CD")
	add("K7Q2XF", "\nbind\tk7q2xf\r\nlater text")
	add("I0O1II", "i0o1ii and I0-O1-II")
	add("K7Q2XF", "prefix .*+?[]()$^ K7Q2XF suffix")
	add("K7Q2XF", "K7Q2XF and ﾋ7ｑ2xf full-width variants")
	add("ZZZZZZ", "")
	f.Fuzz(func(t *testing.T, text string, seed uint64) {
		code := codeFromSeed(seed)
		out := RedactCodes(text, []string{code})
		if spelledSomewhere(out, code) {
			t.Fatalf("a redeemable spelling of %s survived: %q", code, out)
		}
	})
}

const fuzzCodeAlphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

func codeFromSeed(seed uint64) string {
	out := make([]byte, 6)
	for i := range out {
		out[i] = fuzzCodeAlphabet[seed%uint64(len(fuzzCodeAlphabet))]
		seed /= uint64(len(fuzzCodeAlphabet))
	}
	return string(out)
}

func codeSeed(code string) uint64 {
	seed := uint64(0)
	for i := len(code) - 1; i >= 0; i-- {
		seed = seed*uint64(len(fuzzCodeAlphabet)) + uint64(strings.IndexRune(fuzzCodeAlphabet, rune(code[i])))
	}
	return seed
}

// foldCanon maps a rune to the smallest member of its case-folding orbit: the same case-insensitivity
// Go regexp applies, without reusing the redaction's own pattern builder.
func foldCanon(r rune) rune {
	canon := r
	for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
		if f < canon {
			canon = f
		}
	}
	return canon
}

func isAlnumASCII(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// spelledSomewhere reports whether s contains a redeemable spelling of code: its characters in any case,
// up to three non-alphanumeric characters between each pair — the shape `bind` redeems.
func spelledSomewhere(s string, code string) bool {
	cs := []rune(code)
	for i := range cs {
		cs[i] = foldCanon(cs[i])
	}
	rs := []rune(s)
	var match func(pos, j int) bool
	match = func(pos, j int) bool {
		if j == len(cs) {
			return true
		}
		if pos >= len(rs) || foldCanon(rs[pos]) != cs[j] {
			return false
		}
		k := pos + 1
		for sep := 0; ; sep++ {
			if match(k, j+1) {
				return true
			}
			if sep == 3 || k >= len(rs) || isAlnumASCII(rs[k]) {
				return false
			}
			k++
		}
	}
	for start := 0; start < len(rs); start++ {
		if match(start, 0) {
			return true
		}
	}
	return false
}
