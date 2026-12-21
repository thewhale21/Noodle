package hooks

import (
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// Just enough JSON to edit settings.json without reshuffling it: objects keep their key order, and
// strings and numbers keep their original spelling. Prints the way `jq .` does.

type kind int

const (
	kNull kind = iota
	kBool
	kNumber
	kString
	kArray
	kObject
)

type pair struct {
	key string
	val *value
}

type value struct {
	kind  kind
	b     bool
	num   string   // original spelling
	str   string   // decoded
	raw   string   // original quoted spelling, when parsed from a file
	items []*value // array
	pairs []pair   // object
}

func (v *value) isObject() bool { return v != nil && v.kind == kObject }
func (v *value) isArray() bool  { return v != nil && v.kind == kArray }
func (v *value) isNull() bool   { return v == nil || v.kind == kNull }

func str(s string) *value    { return &value{kind: kString, str: s} }
func obj(p ...pair) *value   { return &value{kind: kObject, pairs: p} }
func arr(i ...*value) *value { return &value{kind: kArray, items: i} }

func (v *value) get(key string) *value {
	if v == nil || v.kind != kObject {
		return nil
	}
	for _, p := range v.pairs {
		if p.key == key {
			return p.val
		}
	}
	return nil
}

// set replaces a member in place, or appends it (like jq). A nil value deletes it.
func (v *value) set(key string, val *value) {
	if v.kind != kObject {
		return
	}
	for i, p := range v.pairs {
		if p.key == key {
			if val == nil {
				v.pairs = append(v.pairs[:i:i], v.pairs[i+1:]...)
			} else {
				v.pairs[i].val = val
			}
			return
		}
	}
	if val != nil {
		v.pairs = append(v.pairs, pair{key, val})
	}
}

func (v *value) clone() *value {
	if v == nil {
		return nil
	}
	c := *v
	c.items = make([]*value, len(v.items))
	for i, it := range v.items {
		c.items[i] = it.clone()
	}
	c.pairs = make([]pair, len(v.pairs))
	for i, p := range v.pairs {
		c.pairs[i] = pair{p.key, p.val.clone()}
	}
	return &c
}

// ---- Printing ----

func (v *value) pretty(indent string) string {
	var sb strings.Builder
	v.write(&sb, indent, 0)
	return sb.String()
}

func (v *value) write(sb *strings.Builder, indent string, depth int) {
	pad := strings.Repeat(indent, depth+1)
	end := strings.Repeat(indent, depth)
	switch v.kind {
	case kObject:
		if len(v.pairs) == 0 {
			sb.WriteString("{}")
			return
		}
		sb.WriteString("{\n")
		for i, p := range v.pairs {
			sb.WriteString(pad + quote(p.key) + ": ")
			p.val.write(sb, indent, depth+1)
			if i < len(v.pairs)-1 {
				sb.WriteString(",\n")
			} else {
				sb.WriteString("\n")
			}
		}
		sb.WriteString(end + "}")
	case kArray:
		if len(v.items) == 0 {
			sb.WriteString("[]")
			return
		}
		sb.WriteString("[\n")
		for i, it := range v.items {
			sb.WriteString(pad)
			it.write(sb, indent, depth+1)
			if i < len(v.items)-1 {
				sb.WriteString(",\n")
			} else {
				sb.WriteString("\n")
			}
		}
		sb.WriteString(end + "]")
	case kString:
		if v.raw != "" {
			sb.WriteString(v.raw)
		} else {
			sb.WriteString(quote(v.str))
		}
	case kNumber:
		sb.WriteString(v.num)
	case kBool:
		if v.b {
			sb.WriteString("true")
		} else {
			sb.WriteString("false")
		}
	default:
		sb.WriteString("null")
	}
}

func quote(s string) string {
	var sb strings.Builder
	sb.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			sb.WriteString(`\"`)
		case '\\':
			sb.WriteString(`\\`)
		case '\n':
			sb.WriteString(`\n`)
		case '\t':
			sb.WriteString(`\t`)
		case '\r':
			sb.WriteString(`\r`)
		case '\b':
			sb.WriteString(`\b`)
		case '\f':
			sb.WriteString(`\f`)
		default:
			if r < 0x20 || r == 0x7f {
				sb.WriteString(`\u` + pad4(strconv.FormatInt(int64(r), 16)))
			} else {
				sb.WriteRune(r)
			}
		}
	}
	sb.WriteByte('"')
	return sb.String()
}

func pad4(s string) string { return strings.Repeat("0", 4-len(s)) + s }

// indentOf is the file's own indent (first indented line), so a 4-space or tab file stays that way. jq's 2 otherwise.
func indentOf(text string) string {
	lines := strings.Split(text, "\n")
	for _, line := range lines[min(1, len(lines)):] {
		lead := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		if lead != "" {
			if strings.Trim(lead, "\t") == "" {
				return "\t"
			}
			return lead
		}
	}
	return "  "
}

// ---- Parsing ----

type parser struct {
	b     []byte
	i     int
	depth int
}

func parse(text string) *value {
	p := &parser{b: []byte(text)}
	v := p.value()
	if v == nil {
		return nil
	}
	p.skip()
	if p.i != len(p.b) {
		return nil
	}
	return v
}

func (p *parser) skip() {
	for p.i < len(p.b) && (p.b[p.i] == ' ' || p.b[p.i] == '\t' || p.b[p.i] == '\n' || p.b[p.i] == '\r') {
		p.i++
	}
}

func (p *parser) value() *value {
	p.skip()
	if p.i >= len(p.b) || p.depth >= 512 {
		return nil
	}
	switch p.b[p.i] {
	case '{':
		return p.object()
	case '[':
		return p.array()
	case '"':
		start := p.i
		s, ok := p.string()
		if !ok {
			return nil
		}
		return &value{kind: kString, str: s, raw: string(p.b[start:p.i])}
	case 't':
		return p.word("true", &value{kind: kBool, b: true})
	case 'f':
		return p.word("false", &value{kind: kBool})
	case 'n':
		return p.word("null", &value{kind: kNull})
	}
	return p.number()
}

func (p *parser) word(w string, v *value) *value {
	if p.i+len(w) > len(p.b) || string(p.b[p.i:p.i+len(w)]) != w {
		return nil
	}
	p.i += len(w)
	return v
}

func (p *parser) digits() bool {
	s := p.i
	for p.i < len(p.b) && p.b[p.i] >= '0' && p.b[p.i] <= '9' {
		p.i++
	}
	return p.i > s
}

func (p *parser) number() *value {
	start := p.i
	if p.i < len(p.b) && p.b[p.i] == '-' {
		p.i++
	}
	if !p.digits() {
		return nil
	}
	if p.i < len(p.b) && p.b[p.i] == '.' {
		p.i++
		if !p.digits() {
			return nil
		}
	}
	if p.i < len(p.b) && (p.b[p.i]|0x20) == 'e' {
		p.i++
		if p.i < len(p.b) && (p.b[p.i] == '+' || p.b[p.i] == '-') {
			p.i++
		}
		if !p.digits() {
			return nil
		}
	}
	return &value{kind: kNumber, num: string(p.b[start:p.i])}
}

func (p *parser) string() (string, bool) {
	p.i++ // opening quote
	var out strings.Builder
	var units []uint16
	flush := func() {
		if len(units) > 0 {
			out.WriteString(string(utf16.Decode(units)))
			units = units[:0]
		}
	}
	run := p.i
	for p.i < len(p.b) {
		c := p.b[p.i]
		if c < 0x20 {
			return "", false
		}
		if c != '"' && c != '\\' {
			p.i++
			continue
		}
		if run < p.i || c == '"' {
			flush()
			out.Write(p.b[run:p.i])
		}
		p.i++
		if c == '"' {
			s := out.String()
			if !utf8.ValidString(s) {
				return "", false
			}
			return s, true
		}
		if p.i >= len(p.b) {
			return "", false
		}
		e := p.b[p.i]
		p.i++
		if e == 'u' {
			if p.i+4 > len(p.b) {
				return "", false
			}
			n, err := strconv.ParseUint(string(p.b[p.i:p.i+4]), 16, 16)
			if err != nil {
				return "", false
			}
			units = append(units, uint16(n))
			p.i += 4
		} else {
			flush()
			switch e {
			case '"':
				out.WriteByte('"')
			case '\\':
				out.WriteByte('\\')
			case '/':
				out.WriteByte('/')
			case 'b':
				out.WriteByte('\b')
			case 'f':
				out.WriteByte('\f')
			case 'n':
				out.WriteByte('\n')
			case 'r':
				out.WriteByte('\r')
			case 't':
				out.WriteByte('\t')
			default:
				return "", false
			}
		}
		run = p.i
	}
	return "", false
}

func (p *parser) array() *value {
	p.i++
	p.depth++
	defer func() { p.depth-- }()
	a := arr()
	p.skip()
	if p.i < len(p.b) && p.b[p.i] == ']' {
		p.i++
		return a
	}
	for {
		v := p.value()
		if v == nil {
			return nil
		}
		a.items = append(a.items, v)
		p.skip()
		if p.i >= len(p.b) {
			return nil
		}
		if p.b[p.i] == ',' {
			p.i++
			continue
		}
		if p.b[p.i] == ']' {
			p.i++
			return a
		}
		return nil
	}
}

func (p *parser) object() *value {
	p.i++
	p.depth++
	defer func() { p.depth-- }()
	o := obj()
	p.skip()
	if p.i < len(p.b) && p.b[p.i] == '}' {
		p.i++
		return o
	}
	for {
		p.skip()
		if p.i >= len(p.b) || p.b[p.i] != '"' {
			return nil
		}
		key, ok := p.string()
		if !ok {
			return nil
		}
		p.skip()
		if p.i >= len(p.b) || p.b[p.i] != ':' {
			return nil
		}
		p.i++
		v := p.value()
		if v == nil {
			return nil
		}
		o.set(key, v) // a repeated key keeps its first spot and takes the last value, like jq
		p.skip()
		if p.i >= len(p.b) {
			return nil
		}
		if p.b[p.i] == ',' {
			p.i++
			continue
		}
		if p.b[p.i] == '}' {
			p.i++
			return o
		}
		return nil
	}
}
