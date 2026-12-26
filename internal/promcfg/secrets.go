package promcfg

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/OpsKiln/promdraft/internal/yamledit"
)

// Redactor hides secrets before a file leaves the server. Every secret becomes
// a marker such as <redacted:1f2e3d4c5b6a7988>. When the user saves the file,
// the marker turns back into the original text. A marker is a keyed hash, so a
// changed password still shows up in a diff, and nobody can guess the password
// from the marker.
type Redactor struct{ Key []byte }

// Secret is the original text behind one marker.
type Secret struct {
	key, raw, value string
}

// Secrets maps markers to the original text.
type Secrets map[string]Secret

var secretKeys = map[string]bool{
	"password": true, "credentials": true, "bearer_token": true, "client_secret": true,
	"client_certificate_key": true, "secret_key": true, "secrets": true, "token": true,
	"auth_token": true, "access_token": true, "api_key": true, "apikey": true,
	"private_key": true, "key_passphrase": true, "service_account_key": true,
	"application_secret": true, "application_credential_secret": true,
	"consumer_key": true, "proxy_connect_header": true, "secret": true,
}

const commentKey = "#"

var (
	marker     = regexp.MustCompile(`<redacted:[0-9a-f]{16}>`)
	urlLogin   = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^/\s"'@]*:[^/\s"'@]+@`)
	oldSetting = regexp.MustCompile(`(?i)\b(?:password|credentials|bearer_token|client_secret|secret_key|token|auth_token|access_token|api_key|apikey|private_key|secret)["']?\s*[:=]\s*(\S.*)$`)
)

// ErrHidden means that a file holds a secret in a layout that PromDraft cannot
// hide, so it shows nothing at all.
var ErrHidden = errors.New("this file holds a secret in a layout that cannot be hidden, so it is not shown; put the secret on one line or use a *_file setting")

type span struct {
	from, to int
	key      string
	value    string
}

// Redact replaces the secrets in a YAML file.
func (r Redactor) Redact(content []byte) (string, Secrets, error) {
	text := string(content)
	known := Secrets{}
	root, err := yamledit.Parse(content)
	if err != nil {
		return "", nil, fmt.Errorf("not valid YAML: %w", err)
	}
	spans, err := findSecrets(text, root)
	if err != nil {
		return "", nil, err
	}
	for i := len(spans) - 1; i >= 0; i-- {
		s := spans[i]
		raw := text[s.from:s.to]
		m := r.marker(s.key, raw)
		known[m] = Secret{s.key, raw, s.value}
		text = text[:s.from] + m + text[s.to:]
	}
	// Prove it: no secret position may hold anything but a marker.
	if len(spans) > 0 {
		root, err := yamledit.Parse([]byte(text))
		if err != nil {
			return "", nil, ErrHidden
		}
		left, err := findSecrets(text, root)
		if err != nil || len(left) > 0 {
			return "", nil, ErrHidden
		}
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		c := commentStart(l)
		if c < 0 {
			continue
		}
		loc := oldSetting.FindStringSubmatchIndex(l[c:])
		var from, to int
		if loc != nil {
			from, to = c+loc[2], c+loc[3]
		} else if u := urlLogin.FindStringIndex(l[c:]); u != nil {
			from, to = c+u[0], c+u[1]
		} else {
			continue
		}
		raw := strings.TrimRight(l[from:to], "\r")
		if marker.MatchString(raw) {
			continue
		}
		m := r.marker(commentKey, raw)
		known[m] = Secret{commentKey, raw, raw}
		lines[i] = l[:from] + m + l[from+len(raw):]
	}
	return strings.Join(lines, "\n"), known, nil
}

// commentStart finds a comment that fills the line or follows a space.
func commentStart(line string) int {
	if t := strings.TrimLeft(line, " \t"); strings.HasPrefix(t, "#") {
		return len(line) - len(t)
	}
	return strings.Index(line, " #")
}

func (r Redactor) marker(key, raw string) string {
	h := hmac.New(sha256.New, r.Key)
	h.Write([]byte(key + "\x00" + raw))
	return "<redacted:" + hex.EncodeToString(h.Sum(nil)[:8]) + ">"
}

// Restore puts the original secrets back. A marker works only under the same
// key as before, so it cannot be moved to a place that reveals the secret.
func (r Redactor) Restore(text string, known Secrets) ([]byte, error) {
	if !marker.MatchString(text) {
		return []byte(text), nil
	}
	root, err := yamledit.Parse([]byte(text))
	if err != nil {
		return nil, fmt.Errorf("not valid YAML: %w", err)
	}
	var spans []span
	var bad error
	walk(root, "", false, func(n *yaml.Node, key string, _ bool) {
		if n.Kind != yaml.ScalarNode || !marker.MatchString(n.Value) {
			return
		}
		s, ok := known[n.Value]
		if !ok || s.key != key {
			bad = fmt.Errorf("line %d: a hidden secret was moved or changed; type the new value instead", n.Line)
			return
		}
		from := offset(text, n.Line, n.Column)
		for _, q := range []string{"", `"`, `'`} {
			if from >= 0 && strings.HasPrefix(text[from:], q+n.Value+q) {
				spans = append(spans, span{from: from, to: from + len(q+n.Value+q), value: s.raw})
				return
			}
		}
		bad = fmt.Errorf("line %d: a hidden secret was changed; type the new value instead", n.Line)
	})
	if bad != nil {
		return nil, bad
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i].from > spans[j].from })
	for _, s := range spans {
		text = text[:s.from] + s.value + text[s.to:]
	}
	lines := strings.Split(text, "\n")
	for i, l := range lines {
		c := commentStart(l)
		loc := marker.FindStringIndex(l)
		if c < 0 || loc == nil || loc[0] < c {
			continue
		}
		if s, ok := known[l[loc[0]:loc[1]]]; ok && s.key == commentKey {
			lines[i] = l[:loc[0]] + s.raw + l[loc[1]:]
		}
	}
	text = strings.Join(lines, "\n")
	if marker.MatchString(text) {
		return nil, errors.New("the file still contains a hidden secret that is unknown; type the new value instead")
	}
	return []byte(text), nil
}

// Hide removes secret values from a message, such as a parser error.
func (k Secrets) Hide(msg string) string {
	for _, s := range k {
		v := s.value
		if len(v) > 7 { // The YAML parser shortens values to 7 characters.
			v = v[:7]
		}
		if len(v) >= 3 && strings.Contains(msg, v) {
			msg = strings.ReplaceAll(strings.ReplaceAll(msg, s.value, "<redacted>"), v, "<redacted>")
		}
	}
	return msg
}

// walk visits every node with the key that it belongs to.
func walk(n *yaml.Node, key string, secret bool, visit func(*yaml.Node, string, bool)) {
	if n == nil {
		return
	}
	visit(n, key, secret)
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := strings.ToLower(n.Content[i].Value)
			isSecret := secret || secretKeys[k] || (k == "key" && key == "tls_config")
			name := k
			if secret {
				name = key
			}
			walk(n.Content[i+1], name, isSecret, visit)
		}
	case yaml.SequenceNode:
		for _, c := range n.Content {
			walk(c, key, secret, visit)
		}
	}
}

func findSecrets(text string, root *yaml.Node) ([]span, error) {
	var out []span
	var bad error
	walk(root, "", false, func(n *yaml.Node, key string, secret bool) {
		if n.Kind == yaml.AliasNode {
			if secret || (n.Alias != nil && n.Alias.Kind == yaml.ScalarNode && urlLogin.MatchString(n.Alias.Value)) {
				bad = ErrHidden
			}
			return
		}
		if n.Kind != yaml.ScalarNode || n.Value == "" || n.Tag == "!!null" || !(secret || urlLogin.MatchString(n.Value)) {
			return
		}
		if marker.MatchString(n.Value) && marker.FindString(n.Value) == n.Value {
			return
		}
		from := offset(text, n.Line, n.Column)
		if from < 0 || n.Anchor != "" {
			bad = ErrHidden
			return
		}
		to := scalarEnd(text, from, n)
		if to <= from {
			bad = ErrHidden
			return
		}
		out = append(out, span{from, to, key, n.Value})
	})
	sort.Slice(out, func(i, j int) bool { return out[i].from < out[j].from })
	return out, bad
}

func scalarEnd(text string, from int, n *yaml.Node) int {
	rest := text[from:]
	switch {
	case n.Style&yaml.DoubleQuotedStyle != 0:
		if rest[0] != '"' {
			return -1
		}
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\\' {
				i++
			} else if rest[i] == '"' {
				return from + i + 1
			}
		}
	case n.Style&yaml.SingleQuotedStyle != 0:
		if rest[0] != '\'' {
			return -1
		}
		for i := 1; i < len(rest); i++ {
			if rest[i] == '\'' {
				if i+1 < len(rest) && rest[i+1] == '\'' {
					i++
					continue
				}
				return from + i + 1
			}
		}
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		if rest[0] != '|' && rest[0] != '>' {
			return -1
		}
		lineStart := strings.LastIndexByte(text[:from], '\n') + 1
		head := text[lineStart:from]
		base := len(head) - len(strings.TrimLeft(head, " -"))
		end := from + lineLen(rest)
		pos := end
		for pos < len(text) {
			next := text[pos+1:]
			l := next[:lineLen(next)]
			t := strings.TrimLeft(l, " ")
			if strings.TrimSpace(t) != "" && len(l)-len(t) <= base {
				break
			}
			pos += 1 + len(l)
			if strings.TrimSpace(t) != "" {
				end = pos
			}
		}
		return end
	default:
		if strings.HasPrefix(rest, n.Value) {
			return from + len(n.Value)
		}
	}
	return -1
}

func lineLen(s string) int {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return i
	}
	return len(s)
}

func offset(text string, line, col int) int {
	pos := 0
	for ; line > 1; line-- {
		i := strings.IndexByte(text[pos:], '\n')
		if i < 0 {
			return -1
		}
		pos += i + 1
	}
	if pos == 0 && strings.HasPrefix(text, "\ufeff") {
		pos = len("\ufeff")
	}
	for ; col > 1; col-- {
		if pos >= len(text) {
			return -1
		}
		_, size := utf8.DecodeRuneInString(text[pos:])
		pos += size
	}
	if pos >= len(text) {
		return -1
	}
	return pos
}
