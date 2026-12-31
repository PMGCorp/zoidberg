// Package redact keeps secrets out of text that is shown: command output,
// response bodies and errors.
package redact

import (
	"cmp"
	"encoding/json/v2"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf16"
	"unicode/utf8"
)

// Forms returns each secret as a program or server may echo it back: as is, and
// escaped for JSON (also with \/ for /, with every non-ASCII character as a \u
// escape as Python writes it, and with & < > as Go writes them, in either case of hex), Go strings and URLs (also with the hex of a
// percent escape in lower case), and each of these in lower and in upper case,
// as a server that normalises what it echoes shows it. Each form has control
// characters removed, as Text removes them from the text before matching. A
// secret with white space around it, such as a line end, is also looked for
// without, in all the same forms: what echoes it is often trimmed. A secret
// of only white space has no forms: they would hide the spaces of everything
// shown. The longest come first, so a secret that contains another is replaced whole.
func Forms(secrets []string) []string {
	var forms []string
	add := func(f string) {
		if f = StripControl(f); f != "" {
			forms = append(forms, f)
		}
	}
	// Each secret, and each that trimming changes as it is without.
	all := slices.Clone(secrets)
	for _, secret := range secrets {
		if t := strings.TrimSpace(secret); t != secret {
			all = append(all, t)
		}
	}
	for _, secret := range all {
		if strings.TrimSpace(StripControl(secret)) == "" {
			continue
		}
		for _, s := range []string{secret, strings.ToLower(secret), strings.ToUpper(secret)} {
			add(s)
			add(strings.Trim(strconv.Quote(s), `"`))
			for _, esc := range []string{url.QueryEscape(s), url.PathEscape(s)} {
				add(esc)
				add(percentHex.ReplaceAllStringFunc(esc, strings.ToLower))
			}
			if j, err := json.Marshal(s); err == nil { // fails on invalid UTF-8
				js := string(j[1 : len(j)-1])
				add(js)
				add(strings.ReplaceAll(js, "/", `\/`))
				// As the JSON writers of other languages escape: every non-ASCII character
				// (Python's default), and & < > and U+2028 and U+2029 (Go's default).
				for _, upper := range []bool{false, true} {
					for _, mode := range []int{escASCII, escHTML, escASCII | escHTML} {
						a := escapeJSON(js, upper, mode)
						add(a)
						add(strings.ReplaceAll(a, "/", `\/`))
					}
				}
			}
		}
	}
	slices.Sort(forms)
	forms = slices.Compact(forms)
	slices.SortStableFunc(forms, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	return forms
}

// percentHex is a percent escape, such as %C3.
var percentHex = regexp.MustCompile(`%[0-9A-Fa-f]{2}`)

// What escapeJSON escapes besides what JSON requires.
const (
	escASCII = 1 << iota // every non-ASCII character, a surrogate pair above U+FFFF
	escHTML              // & < > and the line and paragraph separators, as Go's encoding/json does
)

// escapeJSON is the inside of a JSON string with the characters mode says as \u escapes, in
// lower or upper case hex.
func escapeJSON(js string, upperHex bool, mode int) string {
	format := `\u%04x`
	if upperHex {
		format = `\u%04X`
	}
	var b strings.Builder
	for _, r := range js {
		switch {
		case mode&escHTML != 0 && (r == '&' || r == '<' || r == '>' || r == '\u2028' || r == '\u2029'):
			fmt.Fprintf(&b, format, r)
		case r < 0x80 || mode&escASCII == 0:
			b.WriteRune(r)
		case r > 0xffff:
			hi, lo := utf16.EncodeRune(r)
			fmt.Fprintf(&b, format, hi)
			fmt.Fprintf(&b, format, lo)
		default:
			fmt.Fprintf(&b, format, r)
		}
	}
	return b.String()
}

// Text removes terminal control characters other than newline and tab
// first, so that removing them can't put a secret back together, then
// replaces what the forms (from Forms) cover with [redacted]: every byte that any
// occurrence of any form covers, also where occurrences overlap or touch, and each run of
// covered bytes is one [redacted]. So a secret that ends where a longer token starts can't
// leave the token's tail showing, and a short secret can't match inside a [redacted].
//
// Output that holds no form, nearly all of it, costs one pass over the text; only output that
// holds one pays for finding where each form is.
func Text(s string, forms []string) string {
	return hide(StripControl(s), forms, 0)
}

// hide is Text for s without control characters, with the last tail bytes covered too.
func hide(s string, forms []string, tail int) string {
	if tail == 0 && (len(forms) == 0 || replacerFor(forms).Replace(s) == s) {
		return s
	}
	covered := make([]bool, len(s))
	for k := len(s) - tail; k < len(s); k++ {
		covered[k] = true
	}
	for _, f := range forms {
		for from := 0; ; {
			i := strings.Index(s[from:], f)
			if i < 0 {
				break
			}
			i += from
			for k := i; k < i+len(f); k++ {
				covered[k] = true
			}
			from = i + 1 // occurrences may overlap: aa in aaa
		}
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if !covered[i] {
			b.WriteByte(s[i])
			continue
		}
		b.WriteString("[redacted]")
		for i+1 < len(s) && covered[i+1] {
			i++
		}
	}
	return b.String()
}

// replacers keeps the replacer made for each list of forms, which Text uses to tell whether a form
// is in the text at all: the same list is used for every write of a run's output, and making one
// for a list of hundreds of forms costs more than a write.
var replacers struct {
	sync.Mutex
	byForms map[string]*strings.Replacer
	forms   int // the forms in all of them
}

// maxCachedForms bounds the forms replacers keeps, which is what its memory grows with (about 550
// bytes a form: 1000 secrets are some 30000 forms and 16 MB, so this keeps up to some 55 MB): when a
// list would go over it, the cache starts again, and a list that is over it alone is not kept.
const maxCachedForms = 100000

func replacerFor(forms []string) *strings.Replacer {
	key := strings.Join(forms, "\x00") // a form has no control characters but newline and tab
	replacers.Lock()
	defer replacers.Unlock()
	if r, ok := replacers.byForms[key]; ok {
		return r
	}
	pairs := make([]string, 0, 2*len(forms))
	for _, f := range forms {
		pairs = append(pairs, f, "[redacted]")
	}
	r := strings.NewReplacer(pairs...)
	if len(forms) > maxCachedForms {
		return r
	}
	if replacers.byForms == nil || replacers.forms+len(forms) > maxCachedForms {
		replacers.byForms = map[string]*strings.Replacer{}
		replacers.forms = 0
	}
	replacers.byForms[key] = r
	replacers.forms += len(forms)
	return r
}

// TextCut is Text for text that was cut off at the end, such as output
// kept only up to a limit: a secret the cut went through is no longer whole,
// so when cut is true, the longest start of any form at the very end is hidden
// too, together with what the forms cover. The cut may be inside a character; its
// bytes are matched as they are, not as the U+FFFD that StripControl makes of them.
func TextCut(s string, forms []string, cut bool) string {
	if !cut {
		return Text(s, forms)
	}
	k := 0 // the bytes of a character the cut went through
	for i := 1; i <= min(3, len(s)); i++ {
		if utf8.RuneStart(s[len(s)-i]) {
			if !utf8.FullRune([]byte(s[len(s)-i:])) {
				k = i
			}
			break
		}
	}
	head, partial := StripControl(s[:len(s)-k]), s[len(s)-k:]
	if tail := startAtEnd(head+partial, forms); tail >= max(k, 1) {
		return hide(head+partial, forms, tail)
	}
	s = head + StripControl(partial)
	return hide(s, forms, startAtEnd(s, forms))
}

// startAtEnd is the length of the longest start of any form (not the whole form) that s ends with.
func startAtEnd(s string, forms []string) int {
	best := 0
	for _, f := range forms {
		for n := min(len(f)-1, len(s)); n > best; n-- {
			if strings.HasSuffix(s, f[:n]) {
				best = n
				break
			}
		}
	}
	return best
}

// Output is what may be shown of a command's output that was kept up to max bytes: redacted,
// and when it reached max, cut there, maybe through a secret, so the start of a form at the
// very end is taken out too and the text says it was cut.
func Output(b []byte, forms []string, max int) string {
	if len(b) < max {
		return Text(string(b), forms)
	}
	return TextCut(string(b), forms, true) + cutNote
}

const cutNote = "\n[output cut at 1 MiB]\n"

// Hide is Output, but where forms cover nothing of b it is b itself, so that
// text with no secret in it is shown byte for byte as it was.
func Hide(b []byte, forms []string, max int) []byte {
	if len(forms) == 0 {
		return b
	}
	s := TextCut(string(b), forms, len(b) >= max)
	if s == StripControl(string(b)) {
		return b
	}
	if len(b) >= max {
		s += cutNote
	}
	return []byte(s)
}

// Hider returns Hide with forms and max, nil when there are no forms.
func Hider(forms []string, max int) func([]byte) []byte {
	if len(forms) == 0 {
		return nil
	}
	return func(b []byte) []byte { return Hide(b, forms, max) }
}

// Holder returns a func that says whether a value holds one of secrets: as it
// is, or written in another of the ways Forms knows. A secret of only white
// space is looked for only as it is, since its other forms, such as a +, are in
// ordinary values.
func Holder(secrets []string) func(value string) bool {
	forms := Forms(secrets)
	return func(value string) bool {
		asItIs := slices.ContainsFunc(secrets, func(secret string) bool {
			return secret != "" && strings.Contains(value, secret)
		})
		return asItIs || Text(value, forms) != StripControl(value)
	}
}

// StripControl removes terminal control characters other than newline and
// tab.
func StripControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 && r != '\n' && r != '\t' || r == 0x7f || r >= 0x80 && r < 0xa0 {
			return -1
		}
		return r
	}, s)
}
