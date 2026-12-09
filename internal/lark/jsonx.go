package lark

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Obj is a JSON object that remembers the order of its members, the way a JavaScript object does: some of
// Feishu's shapes are read "first member that is an object", which only means something in order.
type Obj struct {
	keys []string
	m    map[string]any
}

func newObj() *Obj { return &Obj{m: map[string]any{}} }

// NewObj is an ordered object of the given key/value pairs, for callers outside this package.
func NewObj(kv ...any) *Obj {
	o := newObj()
	for i := 0; i+1 < len(kv); i += 2 {
		o.set(kv[i].(string), kv[i+1])
	}
	return o
}

func (o *Obj) set(k string, v any) {
	if _, seen := o.m[k]; !seen {
		o.keys = append(o.keys, k)
	}
	o.m[k] = v
}

// Get answers for a nil object too, so a missing member is simply nothing.
func (o *Obj) Get(k string) any { return o.get(k) }

// Every method answers for a nil object too, so a missing member is simply nothing.
func (o *Obj) get(k string) any {
	if o == nil {
		return nil
	}
	return o.m[k]
}

func (o *Obj) has(k string) bool {
	if o == nil {
		return false
	}
	_, ok := o.m[k]
	return ok
}

func (o *Obj) Keys() []string {
	if o == nil {
		return nil
	}
	return o.keys
}

func (o *Obj) Values() []any {
	if o == nil {
		return nil
	}
	out := make([]any, 0, len(o.keys))
	for _, k := range o.keys {
		out = append(out, o.m[k])
	}
	return out
}

// MarshalJSON writes the members in their order.
func (o *Obj) MarshalJSON() ([]byte, error) {
	if o == nil {
		return []byte("null"), nil
	}
	var b bytes.Buffer
	b.WriteByte('{')
	for i, k := range o.keys {
		if i > 0 {
			b.WriteByte(',')
		}
		kb, _ := jsonString(k)
		b.Write(kb)
		b.WriteByte(':')
		vb, err := stringify(o.m[k])
		if err != nil {
			return nil, err
		}
		b.Write(vb)
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// Parse reads JSON keeping member order: objects come back as *Obj, arrays as []any, numbers as float64.
func Parse(data []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	v, err := readValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, fmt.Errorf("unexpected text after the JSON value")
	}
	return v, nil
}

func readValue(dec *json.Decoder) (any, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch tok {
	case json.Delim('{'):
		o := newObj()
		for dec.More() {
			keyTok, err := dec.Token()
			if err != nil {
				return nil, err
			}
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			o.set(keyTok.(string), v)
		}
		_, err = dec.Token()
		return o, err
	case json.Delim('['):
		list := []any{} // an empty array is a list, not nothing
		for dec.More() {
			v, err := readValue(dec)
			if err != nil {
				return nil, err
			}
			list = append(list, v)
		}
		_, err = dec.Token()
		return list, err
	default:
		if n, ok := tok.(json.Number); ok {
			f, err := n.Float64()
			if err != nil {
				return nil, err
			}
			return f, nil
		}
		return tok, nil
	}
}

// stringify writes JSON the way `JSON.stringify` does: no HTML escaping, no spaces, member order kept.
func stringify(v any) ([]byte, error) {
	switch x := v.(type) {
	case *Obj:
		return x.MarshalJSON()
	case []string:
		items := make([]any, len(x))
		for i, s := range x {
			items[i] = s
		}
		return stringify(items)
	case []any:
		var b bytes.Buffer
		b.WriteByte('[')
		for i, item := range x {
			if i > 0 {
				b.WriteByte(',')
			}
			ib, err := stringify(item)
			if err != nil {
				return nil, err
			}
			b.Write(ib)
		}
		b.WriteByte(']')
		return b.Bytes(), nil
	case string:
		return jsonString(x)
	case nil, bool, float64, int, int64:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return nil, err
		}
		return bytes.TrimRight(buf.Bytes(), "\n"), nil
	case json.RawMessage:
		return x, nil
	default:
		var buf bytes.Buffer
		enc := json.NewEncoder(&buf)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(x); err != nil {
			return nil, err
		}
		return bytes.TrimRight(buf.Bytes(), "\n"), nil
	}
}

func jsonString(s string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

// Stringify is `JSON.stringify` for the values this package builds.
func Stringify(v any) string {
	b, err := stringify(v)
	if err != nil {
		return ""
	}
	return string(b)
}

func obj(v any) *Obj {
	if o, ok := v.(*Obj); ok {
		return o
	}
	return nil
}

func list(v any) []any {
	if l, ok := v.([]any); ok {
		return l
	}
	return nil
}

// str: a string as it is, anything else as nothing.
func str(v any) string {
	if s, ok := v.(string); ok {
		return s
	}
	return ""
}

// scalar: a string or a number as Feishu prints it; anything else as nothing.
func scalar(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case float64:
		return jsNumber(x)
	}
	return ""
}

// jsNumber prints a number the way JavaScript's String() does, as far as Feishu's numbers go.
func jsNumber(f float64) string {
	if f == float64(int64(f)) && f < 1e21 && f > -1e21 {
		return fmt.Sprintf("%d", int64(f))
	}
	return strings.ToLower(fmt.Sprintf("%g", f))
}

func truthy(v any) bool {
	switch x := v.(type) {
	case nil:
		return false
	case bool:
		return x
	case string:
		return x != ""
	case float64:
		return x != 0
	case *Obj, []any:
		return true
	}
	return true
}

// safeParse: a JSON string read, anything else as nothing.
func safeParse(raw any) any {
	s, ok := raw.(string)
	if !ok || s == "" {
		return nil
	}
	v, err := Parse([]byte(s))
	if err != nil {
		return nil
	}
	return v
}

// jsParseInt reads the leading digits of what JavaScript's `parseInt(String(x), 10)` would.
func jsParseInt(v any) (float64, bool) {
	s := scalar(v)
	if v == nil {
		s = "0"
	}
	s = strings.TrimLeft(s, " \t\n\r\f\v")
	end := 0
	if end < len(s) && (s[end] == '-' || s[end] == '+') {
		end++
	}
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 || (end == 1 && (s[0] == '-' || s[0] == '+')) {
		return 0, false
	}
	var f float64
	fmt.Sscanf(s[:end], "%f", &f)
	return f, true
}
