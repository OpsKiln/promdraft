// Package yamledit changes one part of a YAML document and leaves every other
// byte alone, so that comments, ordering and formatting survive form edits.
//
// It never re-encodes the whole file. It finds the smallest key or list item
// that differs, replaces only those lines, and then proves that the result has
// exactly the requested meaning. When it cannot prove that, it returns an error
// and the caller keeps the original text.
package yamledit

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// ErrUnsafe means the document uses a layout that cannot be edited safely.
var ErrUnsafe = errors.New("this part of the file cannot be edited safely with the form, use the YAML editor")

// Every step parses the whole text again, so both limits keep one edit short.
const (
	maxSteps = 2000
	maxWork  = 64 << 20 // Bytes parsed for one edit.
)

// Parse returns the root node of a single YAML document. The root is nil when
// the document is empty.
func Parse(src []byte) (*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(src))
	var doc yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return nil, nil
		}
		return nil, err
	}
	var second yaml.Node
	if err := dec.Decode(&second); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, err
		}
		return nil, errors.New("only one YAML document per file is supported")
	}
	if len(doc.Content) == 0 {
		return nil, nil
	}
	root := doc.Content[0]
	if root.Kind == yaml.ScalarNode && root.Tag == "!!null" {
		return nil, nil
	}
	return root, nil
}

// Get returns the value of key in a mapping, or nil.
func Get(m *yaml.Node, key string) *yaml.Node {
	m = resolve(m)
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return resolve(m.Content[i+1])
		}
	}
	return nil
}

// Clone makes a deep copy of a node. Aliases keep pointing at their anchor.
func Clone(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i := range n.Content {
		c.Content[i] = Clone(n.Content[i])
	}
	return &c
}

// Set puts a value in a mapping node. A nil value removes the key.
func Set(m *yaml.Node, key string, value *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value != key {
			continue
		}
		if value == nil {
			m.Content = append(m.Content[:i:i], m.Content[i+2:]...)
		} else {
			m.Content[i+1] = value
		}
		return
	}
	if value != nil {
		m.Content = append(m.Content, Str(key), value)
	}
}

// Str makes a string scalar. The encoder quotes it when it needs quotes.
func Str(s string) *yaml.Node {
	n := &yaml.Node{}
	n.SetString(s)
	return n
}

// Map makes an empty mapping.
func Map() *yaml.Node { return &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"} }

// Seq makes a sequence.
func Seq(items ...*yaml.Node) *yaml.Node {
	return &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq", Content: items}
}

// Update rewrites src so that it has the meaning of target.
func Update(src []byte, target *yaml.Node) ([]byte, error) {
	want, err := meaning(target)
	if err != nil {
		return nil, err
	}
	text := string(src)
	crlf := strings.Contains(text, "\r\n")
	if crlf {
		text = strings.ReplaceAll(text, "\r\n", "\n")
	}
	bom := strings.HasPrefix(text, "\ufeff")
	text = strings.TrimPrefix(text, "\ufeff")

	steps, work := maxSteps, 0
	for step := 0; ; step++ {
		work += len(text)
		if step > steps || work > maxWork {
			return nil, ErrUnsafe
		}
		cur, err := Parse([]byte(text))
		if err != nil {
			return nil, fmt.Errorf("%w (%v)", ErrUnsafe, err)
		}
		if step == 0 {
			// Each step settles at least one node. More steps than nodes means
			// that the text only grows and never reaches the target.
			steps = min(maxSteps, count(cur)+count(target))
		}
		got, err := meaning(cur)
		if err != nil {
			return nil, err
		}
		if reflect.DeepEqual(got, want) {
			break
		}
		e := &editor{lines: strings.Split(text, "\n")}
		next, err := e.root(cur, target)
		if err != nil {
			return nil, err
		}
		if next == text {
			return nil, ErrUnsafe
		}
		text = next
	}
	if bom {
		text = "\ufeff" + text
	}
	if crlf {
		text = strings.ReplaceAll(text, "\n", "\r\n")
	}
	return []byte(text), nil
}

func count(n *yaml.Node) int {
	if n == nil {
		return 0
	}
	total := 1
	for _, c := range n.Content {
		total += count(c)
	}
	return total
}

func meaning(n *yaml.Node) (any, error) {
	if n == nil {
		return nil, nil
	}
	var v any
	if err := n.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func same(a, b *yaml.Node) bool {
	x, err1 := meaning(a)
	y, err2 := meaning(b)
	return err1 == nil && err2 == nil && reflect.DeepEqual(x, y)
}

func resolve(n *yaml.Node) *yaml.Node {
	if n != nil && n.Kind == yaml.AliasNode {
		return n.Alias
	}
	return n
}

type editor struct{ lines []string }

func isFlow(n *yaml.Node) bool { return n.Style&yaml.FlowStyle != 0 }

func (e *editor) root(cur, target *yaml.Node) (string, error) {
	if target.Kind != yaml.MappingNode {
		return "", ErrUnsafe
	}
	if cur == nil {
		body, err := encode(target)
		if err != nil {
			return "", err
		}
		text := strings.Join(e.lines, "\n")
		if text != "" && !strings.HasSuffix(text, "\n") {
			text += "\n"
		}
		return text + body, nil
	}
	if cur.Kind != yaml.MappingNode || isFlow(cur) {
		return "", ErrUnsafe
	}
	if err := e.mapping(cur, target, len(e.lines)+1); err != nil {
		return "", err
	}
	return strings.Join(e.lines, "\n"), nil
}

// mapping applies the first difference between two block mappings. Lines are
// numbered from 1 and limit is the first line after the mapping.
func (e *editor) mapping(cur, target *yaml.Node, limit int) error {
	for i := 0; i+1 < len(cur.Content); i += 2 {
		key, val := cur.Content[i], cur.Content[i+1]
		end := limit
		if i+2 < len(cur.Content) {
			end = cur.Content[i+2].Line
		}
		if end <= key.Line {
			return ErrUnsafe
		}
		var want *yaml.Node
		for j := 0; j+1 < len(target.Content); j += 2 {
			if target.Content[j].Value == key.Value {
				want = target.Content[j+1]
				break
			}
		}
		if want == nil {
			return e.deleteKey(cur, i, end)
		}
		if same(val, want) {
			continue
		}
		block := val.Kind == want.Kind && !isFlow(val) && val.Anchor == "" && len(val.Content) > 0 && len(want.Content) > 0
		if block && val.Kind == yaml.MappingNode {
			return e.mapping(val, want, end)
		}
		if block && val.Kind == yaml.SequenceNode {
			return e.sequence(val, want, end)
		}
		return e.replaceKey(key, val, want, end)
	}
	for j := 0; j+1 < len(target.Content); j += 2 {
		found := false
		for i := 0; i+1 < len(cur.Content); i += 2 {
			if cur.Content[i].Value == target.Content[j].Value {
				found = true
				break
			}
		}
		if found {
			continue
		}
		if len(cur.Content) == 0 {
			return ErrUnsafe
		}
		first := cur.Content[0]
		last := cur.Content[len(cur.Content)-2]
		at := e.trim(last.Line, limit, first.Column)
		text, err := encodePair(target.Content[j], target.Content[j+1])
		if err != nil {
			return err
		}
		e.splice(at, at, indent(text, first.Column-1))
		return nil
	}
	return ErrUnsafe
}

// sequence applies the first difference between two block sequences.
func (e *editor) sequence(cur, target *yaml.Node, limit int) error {
	col := cur.Column
	starts := make([]int, len(cur.Content)+1)
	starts[len(cur.Content)] = limit
	for i, item := range cur.Content {
		line := item.Line
		for line >= cur.Line && !e.dashAt(line, col) {
			line--
		}
		if line < cur.Line || (i > 0 && line <= starts[i-1]) {
			return ErrUnsafe
		}
		starts[i] = line
	}
	p := 0
	for p < len(cur.Content) && p < len(target.Content) && same(cur.Content[p], target.Content[p]) {
		p++
	}
	switch {
	case p == len(cur.Content): // Everything matches so far: add the next item.
		if p >= len(target.Content) {
			return ErrUnsafe
		}
		at := e.trim(starts[p-1], limit, col)
		text, err := encode(Seq(target.Content[p]))
		if err != nil {
			return err
		}
		e.splice(at, at, indent(text, col-1))
		return nil
	case p > 0 && inserted(cur.Content, target.Content, p):
		at := e.trim(starts[p-1], starts[p], col) // A new item goes right after the item before it.
		text, err := encode(Seq(target.Content[p]))
		if err != nil {
			return err
		}
		lines := indent(text, col-1)
		if at < starts[p] && strings.TrimSpace(e.lines[at-1]) == "" {
			lines = append([]string{""}, lines...) // Keep the blank line between items.
		}
		e.splice(at, at, lines)
		return nil
	case p == len(target.Content) || (len(cur.Content) > len(target.Content) && p+1 < len(cur.Content) && same(cur.Content[p+1], target.Content[p])):
		from := starts[p]
		// A comment right above an item describes that item. Above the first
		// item it can describe the whole list, so it stays.
		for p > 0 && from-1 > starts[p-1] && e.commentAt(from-1, col) {
			from--
		}
		e.splice(from, e.trim(starts[p], starts[p+1], col), nil)
		return nil
	}
	old, want := cur.Content[p], target.Content[p]
	if old.Kind == yaml.MappingNode && want.Kind == yaml.MappingNode && !isFlow(old) && old.Anchor == "" && len(want.Content) > 0 && old.Line == starts[p] {
		return e.mapping(old, want, starts[p+1])
	}
	text, err := encode(Seq(styled(old, want)))
	if err != nil {
		return err
	}
	e.splice(starts[p], e.trim(starts[p], starts[p+1], col), indent(text, col-1))
	return nil
}

// inserted tells whether target has new items at p, before the item that cur
// has there. Without this the item that follows would be rewritten instead,
// and its comments would end up on another item.
func inserted(cur, target []*yaml.Node, p int) bool {
	for k := p + 1; p < len(cur) && k <= p+len(target)-len(cur) && k < len(target); k++ {
		if same(cur[p], target[k]) {
			return true
		}
	}
	return false
}

func (e *editor) deleteKey(m *yaml.Node, i, end int) error {
	key := m.Content[i]
	stop := e.trim(key.Line, end, key.Column)
	prefix, ok := e.prefix(key)
	if !ok {
		return ErrUnsafe
	}
	if strings.TrimSpace(prefix) == "" {
		e.splice(key.Line, stop, nil)
		return nil
	}
	// The key shares its line with the "- " of a list item, so the next key
	// moves up to that line.
	if i+2 >= len(m.Content) {
		return ErrUnsafe
	}
	next := m.Content[i+2]
	nextPrefix, ok := e.prefix(next)
	if !ok || strings.TrimSpace(nextPrefix) != "" {
		return ErrUnsafe
	}
	line := prefix + strings.TrimPrefix(e.lines[next.Line-1], nextPrefix)
	between := append([]string{line}, e.lines[next.Line:next.Line]...)
	e.splice(key.Line, next.Line+1, between)
	return nil
}

func (e *editor) replaceKey(key, val, want *yaml.Node, end int) error {
	prefix, ok := e.prefix(key)
	if !ok {
		return ErrUnsafe
	}
	k := Clone(key)
	k.HeadComment, k.LineComment, k.FootComment = "", "", ""
	w := styled(val, want)
	if w.Kind == yaml.ScalarNode || isFlow(w) {
		if c := val.LineComment; c != "" {
			w.LineComment = c
		}
	}
	text, err := encodePair(k, w)
	if err != nil {
		return err
	}
	lines := indent(text, key.Column-1)
	lines[0] = prefix + strings.TrimLeft(lines[0], " ")
	e.splice(key.Line, e.trim(key.Line, end, key.Column), lines)
	return nil
}

// styled copies want and keeps the look of the value that it replaces.
func styled(old, want *yaml.Node) *yaml.Node {
	w := Clone(want)
	strip(w)
	if old.Kind != w.Kind {
		return w
	}
	switch w.Kind {
	case yaml.SequenceNode, yaml.MappingNode:
		if len(old.Content) > 0 {
			w.Style = old.Style & yaml.FlowStyle
		}
	case yaml.ScalarNode:
		multi := strings.Contains(w.Value, "\n")
		quoted := old.Style & (yaml.DoubleQuotedStyle | yaml.SingleQuotedStyle)
		if !multi && quoted != 0 && w.Tag == "!!str" {
			w.Style = quoted
		}
		if old.Style&yaml.LiteralStyle != 0 && w.Tag == "!!str" {
			w.Style = yaml.LiteralStyle
		}
	}
	return w
}

// Copy makes a deep copy without the comments.
func Copy(n *yaml.Node) *yaml.Node {
	c := Clone(n)
	strip(c)
	return c
}

func strip(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	for _, c := range n.Content {
		strip(c)
	}
}

// prefix returns the text before a node on its line.
func (e *editor) prefix(n *yaml.Node) (string, bool) {
	if n.Line < 1 || n.Line > len(e.lines) {
		return "", false
	}
	line, col := e.lines[n.Line-1], n.Column-1
	off := 0
	for i := 0; i < col; i++ {
		_, size := utf8.DecodeRuneInString(line[off:])
		if size == 0 {
			return "", false
		}
		off += size
	}
	return line[:off], true
}

func (e *editor) dashAt(line, col int) bool {
	s := e.lines[line-1]
	return len(s) >= col && s[col-1] == '-' && (len(s) == col || s[col] == ' ' || s[col] == '\t') &&
		strings.Trim(s[:col-1], " -") == ""
}

func (e *editor) commentAt(line, col int) bool {
	s := e.lines[line-1]
	return len(s) >= col && s[col-1] == '#' && strings.TrimSpace(s[:col-1]) == ""
}

// trim moves the end of a block up over blank lines and over comments that are
// not indented deeper than the block. Those lines belong to what follows.
func (e *editor) trim(start, end, col int) int {
	for end-1 > start {
		s := e.lines[end-2]
		t := strings.TrimLeft(s, " \t")
		if t != "" && (t[0] != '#' || len(s)-len(t) >= col) {
			break
		}
		end--
	}
	return end
}

// splice replaces the lines [from, to) with other lines.
func (e *editor) splice(from, to int, with []string) {
	out := make([]string, 0, len(e.lines)+len(with))
	out = append(out, e.lines[:from-1]...)
	out = append(out, with...)
	out = append(out, e.lines[to-1:]...)
	e.lines = out
}

func encodePair(k, v *yaml.Node) (string, error) {
	m := Map()
	m.Content = []*yaml.Node{k, v}
	return encode(m)
}

func encode(n *yaml.Node) (string, error) {
	var b bytes.Buffer
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	if err := enc.Encode(n); err != nil {
		return "", err
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

func indent(text string, n int) []string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	pad := strings.Repeat(" ", n)
	for i, l := range lines {
		if l != "" {
			lines[i] = pad + l
		}
	}
	return lines
}
