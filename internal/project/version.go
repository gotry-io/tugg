package project

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// A version is as exact as it was written: {3, 13} stands for the latest 3.13.
type version []int

var plainVersion = regexp.MustCompile(`^[0-9]{1,6}(\.[0-9]{1,6}){0,2}$`)

func parseVersion(text string) (version, bool) {
	if !plainVersion.MatchString(text) {
		return nil, false
	}
	var v version
	for part := range strings.SplitSeq(text, ".") {
		n, _ := strconv.Atoi(part) // the pattern lets only numbers through
		v = append(v, n)
	}
	return v, true
}

func (v version) String() string {
	var parts []string
	for _, n := range v {
		parts = append(parts, strconv.Itoa(n))
	}
	return strings.Join(parts, ".")
}

func (v version) equal(o version) bool { return slices.Equal(v, o) }

func (v version) at(i int) int {
	if i < len(v) {
		return v[i]
	}
	return 0
}

// compare takes a part that is missing for 0.
func (v version) compare(o version) int {
	for i := range 3 {
		if d := v.at(i) - o.at(i); d != 0 {
			return d
		}
	}
	return 0
}

// next is the first version after all that this one stands for.
func (v version) next() version {
	n := slices.Clone(v)
	n[len(n)-1]++
	return n
}

// before is the version nearest below that is as exact.
func (v version) before() (version, bool) {
	n := slices.Clone(v)
	for len(n) > 1 && n[len(n)-1] == 0 {
		n = n[:len(n)-1]
	}
	if n[len(n)-1] == 0 {
		return nil, false
	}
	n[len(n)-1]--
	return n, true
}

// A span has the versions from low on, and those below high, if there is one.
type span struct{ low, high version }

func (s span) and(o span) (span, bool) {
	if o.low.compare(s.low) > 0 {
		s.low = o.low
	}
	if s.high == nil || o.high != nil && o.high.compare(s.high) < 0 {
		s.high = o.high
	}
	return s, s.high == nil || s.low.compare(s.high) < 0
}

// pick is the wanted version, if the span has the latest of what it stands for, and otherwise the
// nearest one.
func (s span) pick(want version) (version, bool) {
	switch latest := want.next(); {
	case s.low.compare(latest) >= 0: // all are newer
		if s.high != nil && s.low.next().compare(s.high) > 0 {
			return s.low, len(s.low) == 3
		}
		return s.low, true
	case s.high == nil || s.high.compare(latest) >= 0:
		return want, true
	}
	v, ok := s.high.before()
	return v, ok && v.next().compare(s.low) > 0
}

// A demand is what one file says about a version.
type demand struct{ file, text string }

// choose finds one version for all demands.
func choose(name, from string, all []demand, parse func(string) ([]span, bool)) (*language, error) {
	spans := []span{{low: version{0}}}
	for _, d := range all {
		some, ok := parse(d.text)
		if !ok {
			return nil, unclear("%s asks for %s %q", d.file, name, d.text)
		}
		var both []span
		for _, a := range spans {
			for _, b := range some {
				if one, ok := a.and(b); ok {
					both = append(both, one)
				}
			}
		}
		if spans = both; len(spans) == 0 {
			return nil, unclear("no version of %s is what %s asks for with %q and what the files before it do", name, d.file, d.text)
		}
		from = d.file
	}
	want, named := usual[name], len(all) > 0
	var best version
	for _, s := range spans {
		if v, ok := s.pick(want); ok && (best == nil || v.equal(want) || !best.equal(want) && v.compare(best) > 0) {
			best = v
		}
	}
	if best == nil {
		return nil, unclear("%s asks for a version of %s that tugg cannot name", from, name)
	}
	return &language{name, best, from, named}, nil
}

var comparison = regexp.MustCompile(`^(>=|<=|==|~=|>|<|=|\^|~)?\s*v?([0-9][0-9.]*?)(\.[*xX])*$`)

// parseNodeRange reads the ranges of npm, as far as they are made of comparisons and "||".
func parseNodeRange(text string) ([]span, bool) {
	var all []span
	for one := range strings.SplitSeq(text, "||") {
		one = strings.TrimSpace(one)
		if low, high, ok := strings.Cut(one, " - "); ok {
			one = ">=" + strings.TrimSpace(low) + " <=" + strings.TrimSpace(high)
		}
		s := span{low: version{0}}
		if one != "*" && one != "" && one != "x" {
			for _, part := range strings.Fields(regexp.MustCompile(`([<>=^~])\s+`).ReplaceAllString(one, "$1")) {
				m := comparison.FindStringSubmatch(part)
				if m == nil || m[1] == "==" || m[1] == "~=" {
					return nil, false
				}
				v, ok := parseVersion(m[2])
				if !ok {
					return nil, false
				}
				b := span{low: v, high: v.next()} // a part of a version stands for all that begin so
				switch m[1] {
				case ">=":
					b.high = nil
				case ">":
					b.low, b.high = v.next(), nil
				case "<":
					b.low, b.high = version{0}, v
				case "<=":
					b.low = version{0}
				case "^":
					b.high = version{v[0] + 1}
				case "~":
					b.high = v[:min(2, len(v))].next()
				}
				if s, ok = s.and(b); !ok {
					return nil, false
				}
			}
		}
		all = append(all, s)
	}
	return all, true
}

// parsePythonRange reads the comparisons of Python's packaging, and the ^ and ~ of Poetry.
func parsePythonRange(text string) ([]span, bool) {
	s := span{low: version{0}}
	for part := range strings.SplitSeq(text, ",") {
		m := comparison.FindStringSubmatch(strings.TrimSpace(part))
		if m == nil {
			return nil, false
		}
		v, ok := parseVersion(m[2])
		if !ok {
			return nil, false
		}
		b := span{low: v, high: v.next()}
		switch m[1] {
		case ">=":
			b.high = nil
		case "<":
			b.low, b.high = version{0}, v
		case "~=": // the last part may grow
			if len(v) == 1 {
				return nil, false
			}
			b.high = v[:len(v)-1].next()
		case "^":
			b.high = version{v[0] + 1}
		case "~":
			b.high = v[:min(2, len(v))].next()
		case ">", "<=": // for Python, 3.13.1 is above 3.13
			if len(v) < 3 {
				return nil, false
			}
			if b.low, b.high = v.next(), nil; m[1] == "<=" {
				b.low, b.high = version{0}, v.next()
			}
		}
		if s, ok = s.and(b); !ok {
			return nil, false
		}
	}
	return []span{s}, true
}
