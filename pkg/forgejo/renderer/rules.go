package renderer

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// bareName is the repository's name: the last /-separated element of the
// forge's "owner/repo", so an owner never reaches the drawing
// (§forgejo/renderer/labels).
func bareName(repository string) string {
	trimmed := strings.TrimRight(repository, "/")
	if i := strings.LastIndex(trimmed, "/"); i >= 0 {
		return trimmed[i+1:]
	}
	return trimmed
}

// SameRepository reports whether two spellings name one repository. The drawing
// keeps only the bare name, but the forge addresses a repository by owner and
// name case-insensitively, so two spellings of one owner/repo are one repository
// while two repositories that share a name under different owners are not
// (§forgejo/renderer/identifiers-and-shapes).
//
// It is exported because the engine's own graph gathering must agree with the
// collapsed view this package produces: an edge the drawing would fold to one
// repository must not reach a node the drawing names by another, and one rule
// stated twice is a rule that can disagree
// (§forgejo/reconciliation/the-tracker-block).
func SameRepository(a, b string) bool {
	return strings.EqualFold(strings.TrimRight(a, "/"), strings.TrimRight(b, "/"))
}

// foldName is a repository name as an identifier carries it: lowercased, with
// every non-alphanumeric character folded to an underscore
// (§forgejo/renderer/identifiers-and-shapes).
func foldName(name string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(name) {
		if r >= 'a' && r <= 'z' || r >= '0' && r <= '9' {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	return b.String()
}

// nodeID is a node's identifier: i_<repo>_<number>, never derived from a title
// (§forgejo/renderer/identifiers-and-shapes).
func nodeID(ref Ref) string {
	return "i_" + foldName(bareName(ref.Repository)) + "_" + fmt.Sprint(ref.Number)
}

// repoID is a collapsed node's identifier: one per repository
// (§forgejo/renderer/collapsing).
func repoID(repository string) string {
	return "i_" + foldName(bareName(repository))
}

// lessRef orders rows by repository name, then number — the name
// case-insensitively, the way the forge addresses a repository
// (§forgejo/renderer/the-source).
func lessRef(a, b Ref) bool {
	x, y := strings.ToLower(bareName(a.Repository)), strings.ToLower(bareName(b.Repository))
	if x != y {
		return x < y
	}
	return a.Number < b.Number
}

// quotable reports whether a URL can be drawn as the anchor's link: it must
// carry a scheme whose whole purpose is navigation to the issue — http or
// https — and nothing that would close the attribute or the label
// (§forgejo/renderer/labels). A javascript: or data: URL quotes cleanly yet
// turns the label into a clickable script, so no other scheme is admitted.
func quotable(url string) bool {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return false
	}
	return !strings.ContainsAny(url, "'\"<> \t\n\r\v\f")
}

// checkStrokes refuses a class the renderer coloured for itself: every hex
// travels in with the graph, read from a label's colour, and an absent or
// malformed one means the caller never read it
// (§forgejo/renderer/classes-and-strokes).
func checkStrokes(s Strokes) error {
	for _, stroke := range []struct {
		class string
		hex   string
	}{
		{"root", s.Root},
		{"tracker", s.Tracker},
		{"member", s.Member},
		{"human_blocking", s.HumanBlocking},
		{"closed", s.Closed},
	} {
		if !isHex(stroke.hex) {
			return fmt.Errorf("renderer: the %s stroke %q is not a #rrggbb travelling with the graph", stroke.class, stroke.hex)
		}
	}
	return nil
}

// isHex reports whether a stroke is a six-digit colour the forge could have
// reported.
func isHex(s string) bool {
	_, ok := hexChannels(s)
	return ok
}

// hexChannels reads the three channels a `#rrggbb` carries, and reports
// whether anything of the kind is there at all. The chip's contrast is the
// reader that needs the channels rather than the shape
// (§forgejo/renderer/label-chips).
func hexChannels(hex string) (channels [3]uint8, ok bool) {
	if len(hex) != 7 || hex[0] != '#' {
		return channels, false
	}
	for i := range channels {
		channel, err := strconv.ParseUint(hex[1+i*2:3+i*2], 16, 8)
		if err != nil {
			return channels, false
		}
		channels[i] = uint8(channel)
	}
	return channels, true
}

// control is the character class no printer should act on: the ones below the
// space, line breaks included, and delete (§forgejo/renderer/labels).
func control(r rune) bool { return r < 0x20 || r == 0x7f }

// printable reports whether a repository name could stand on a source line: no
// control character, and no space at all — a line break would end the line it is
// drawn on and any other control byte would reach whatever prints the source
// unrendered (§forgejo/renderer/labels).
func printable(name string) bool {
	for _, r := range name {
		if control(r) || unicode.IsSpace(r) {
			return false
		}
	}
	return true
}

// escapeText keeps a label's HTML to <br/> and the anchor: the graph's free text
// becomes entity references where it would be markup, and the characters no
// printer should act on — the control class — are dropped rather than left raw
// (§forgejo/renderer/labels).
func escapeText(text string) string {
	text = strings.Map(func(r rune) rune {
		if control(r) {
			return -1
		}
		return r
	}, text)
	text = strings.ReplaceAll(text, "&", "&amp;")
	text = strings.ReplaceAll(text, "<", "&lt;")
	text = strings.ReplaceAll(text, ">", "&gt;")
	return strings.ReplaceAll(text, `"`, "&quot;")
}

// sanitizeSummary keeps the label's free text whole as single-spaced, escaped
// prose: every word a caller hands over is drawn, and only the whitespace and
// the markup are touched (§forgejo/renderer/labels).
func sanitizeSummary(summary string) string {
	return escapeText(strings.Join(strings.Fields(summary), " "))
}

// wrapLabel breaks a label's text past about 30 characters: the first break
// falls after the separator, the rest fall at spaces so no line runs past the
// budget (§forgejo/renderer/labels).
func wrapLabel(text string) string {
	if len([]rune(text)) <= labelWrapBudget {
		return text
	}
	head, rest, found := strings.Cut(text, separator)
	if !found {
		return strings.Join(greedyWrap(strings.Fields(text)), "<br/>")
	}
	lines := append([]string{head + strings.TrimSuffix(separator, " ")}, greedyWrap(strings.Fields(rest))...)
	return strings.Join(lines, "<br/>")
}

// greedyWrap fills lines to the budget, breaking at spaces
// (§forgejo/renderer/labels).
func greedyWrap(words []string) []string {
	var lines []string
	line := ""
	for _, word := range words {
		switch {
		case line == "":
			line = word
		case len([]rune(line))+1+len([]rune(word)) <= labelWrapBudget:
			line += " " + word
		default:
			lines = append(lines, line)
			line = word
		}
	}
	if line != "" {
		lines = append(lines, line)
	}
	return lines
}
