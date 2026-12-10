package digest

import "strings"

// placeholder stands for a name that reduces to nothing.
const placeholder = "unnamed"

// Reduce returns name with every character outside [A-Za-z0-9._/-] mapped
// to '-', runs of '-' collapsed to one, '-' trimmed from both ends, and the
// result cut to at most limit bytes; a limit below 1 cuts nothing. A name
// that reduces to nothing comes back as "unnamed".
func Reduce(name string, limit int) string {
	if s, ok := reduce(name, limit); ok {
		return s
	}
	return placeholder
}

// ReduceOrEmpty is Reduce, except that a name that reduces to nothing comes
// back empty rather than as "unnamed", for a name that may be absent.
func ReduceOrEmpty(name string, limit int) string {
	s, _ := reduce(name, limit)
	return s
}

// reduce is Reduce, with ok false when nothing is left.
func reduce(name string, limit int) (string, bool) {
	var b strings.Builder
	b.Grow(len(name))
	dash := false
	for _, r := range name {
		if !allowed(r) {
			r = '-'
		}
		if r == '-' {
			if dash {
				continue
			}
			dash = true
		} else {
			dash = false
		}
		b.WriteRune(r)
	}
	s := strings.Trim(b.String(), "-")
	if limit > 0 && len(s) > limit {
		s = strings.TrimRight(s[:limit], "-")
	}
	return s, s != ""
}

// reducePath maps every character of a repository or host name outside
// [A-Za-z0-9._/-] to '-' and cuts the result to limit bytes, without
// collapsing or trimming, so a valid name such as "a--b-" keeps pointing
// at the real repository. An empty name comes back as "unnamed".
func reducePath(name string, limit int) string {
	s := strings.Map(func(r rune) rune {
		if allowed(r) {
			return r
		}
		return '-'
	}, name)
	if limit > 0 && len(s) > limit {
		s = s[:limit]
	}
	if s == "" {
		return placeholder
	}
	return s
}

func allowed(r rune) bool {
	switch {
	case 'a' <= r && r <= 'z', 'A' <= r && r <= 'Z', '0' <= r && r <= '9':
		return true
	}
	return r == '.' || r == '_' || r == '/' || r == '-'
}
