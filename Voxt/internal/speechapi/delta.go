package speechapi

import "strings"

// deltas turns a live transcript's whole hypotheses, which may still
// change, into text that only grows: what two hypotheses in a row agree
// on.
type deltas struct{ last, sent string }

// partial takes the next hypothesis and returns the text to add.
func (d *deltas) partial(text string) string {
	stable := commonPrefix(d.last, text)
	d.last = text
	return d.grow(stable)
}

// final takes the final text and returns the rest of it; nothing when it
// differs from what was sent: the completed event has the whole text.
func (d *deltas) final(text string) string { return d.grow(text) }

func (d *deltas) grow(text string) string {
	more, ok := strings.CutPrefix(text, d.sent)
	if !ok || more == "" {
		return ""
	}
	d.sent = text
	return more
}

func commonPrefix(a, b string) string {
	other := []rune(b)
	n := 0
	for i, r := range []rune(a) {
		if i >= len(other) || other[i] != r {
			break
		}
		n += len(string(r))
	}
	return a[:n]
}
