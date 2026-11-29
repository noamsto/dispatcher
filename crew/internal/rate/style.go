package rate

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/noamsto/dispatcher/crew/internal/style"
)

// scale shades the figures of one comparison group: the best green and the
// worst red. It is live only when two or more figures differ.
type scale struct {
	lo, hi     float64
	higherGood bool
	live       bool
}

func newScale(vals []float64, higherGood bool) scale {
	if len(vals) < 2 {
		return scale{}
	}
	lo, hi := vals[0], vals[0]
	for _, v := range vals {
		lo, hi = min(lo, v), max(hi, v)
	}
	return scale{lo: lo, hi: hi, higherGood: higherGood, live: lo != hi}
}

func (sc scale) paint(st style.Style, v float64, text string) string {
	if !sc.live {
		return text
	}
	best, worst := sc.hi, sc.lo
	if !sc.higherGood {
		best, worst = sc.lo, sc.hi
	}
	switch v {
	case best:
		return st.Green(text)
	case worst:
		return st.Red(text)
	}
	return text
}

var (
	fieldRE  = regexp.MustCompile(`\S+`)
	leadNumE = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?`)
)

// cellValue is the figure a table cell leads with ("90(10)" is 90); a cell
// with no leading number, such as "—", has none.
func cellValue(cell string) (float64, bool) {
	m := leadNumE.FindString(cell)
	if m == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(m, 64)
	return v, err == nil
}

// styleReport colours the text report's table and legend. Only the non-space
// text of a cell is wrapped, so stripping SGR gives s back exactly.
func styleReport(st style.Style, s string) string {
	if !st.On {
		return s
	}
	lines := strings.Split(s, "\n")
	end := slicesIndexBlank(lines)
	hdr := fieldRE.FindAllStringIndex(lines[0], -1)
	names := make([]string, len(hdr))
	for i, sp := range hdr {
		names[i] = lines[0][sp[0]:sp[1]]
	}
	col := func(name string) int {
		for i, n := range names {
			if n == name {
				return i
			}
		}
		return -1
	}

	type cell struct {
		text string
		sp   []int
	}
	body := make(map[int][]cell)
	for i := 1; i < end; i++ {
		spans := fieldRE.FindAllStringIndex(lines[i], -1)
		if len(spans) != len(names) {
			continue
		}
		cs := make([]cell, len(spans))
		for c, sp := range spans {
			cs[c] = cell{lines[i][sp[0]:sp[1]], sp}
		}
		body[i] = cs
	}

	tierCol := col("tier")
	cohortCol := col("cohort")
	group := func(i int) string {
		if tierCol < 0 {
			return ""
		}
		if cohortCol >= 0 {
			return body[i][tierCol].text + "/" + body[i][cohortCol].text
		}
		return body[i][tierCol].text
	}
	shade := map[[2]int]func(string) string{}
	for _, m := range []struct {
		name       string
		higherGood bool
	}{{"merge%", true}, {"rework", false}, {"cost", false}} {
		c := col(m.name)
		if c < 0 {
			continue
		}
		byGroup := map[string][]float64{}
		for i, cs := range body {
			if v, ok := cellValue(cs[c].text); ok && !strings.HasSuffix(cs[c].text, "!") {
				byGroup[group(i)] = append(byGroup[group(i)], v)
			}
		}
		for i, cs := range body {
			v, ok := cellValue(cs[c].text)
			if !ok || strings.HasSuffix(cs[c].text, "!") {
				continue
			}
			sc := newScale(byGroup[group(i)], m.higherGood)
			shade[[2]int{i, c}] = func(t string) string { return sc.paint(st, v, t) }
		}
	}

	render := func(line string, spans [][]int, f func(c int, text string) string) string {
		var b strings.Builder
		prev := 0
		for c, sp := range spans {
			b.WriteString(line[prev:sp[0]])
			b.WriteString(f(c, line[sp[0]:sp[1]]))
			prev = sp[1]
		}
		b.WriteString(line[prev:])
		return b.String()
	}

	lines[0] = render(lines[0], hdr, func(_ int, t string) string { return st.Bold(t) })
	for i, cs := range body {
		spans := make([][]int, len(cs))
		for c := range cs {
			spans[c] = cs[c].sp
		}
		lines[i] = render(lines[i], spans, func(c int, t string) string {
			if strings.HasSuffix(t, "!") {
				return st.Dim(t)
			}
			if f := shade[[2]int{i, c}]; f != nil {
				return f(t)
			}
			return t
		})
	}
	for i := end + 1; i < len(lines) && lines[i] != ""; i++ {
		lines[i] = st.Dim(lines[i])
	}
	return strings.Join(lines, "\n")
}

func slicesIndexBlank(lines []string) int {
	for i, l := range lines {
		if l == "" {
			return i
		}
	}
	return len(lines)
}

// adviseScales are the shading scales across every advise row, one per figure.
type adviseScales struct{ repoMerge, pooledMerge, rework, burn scale }

func figures(rows []adviseRow, get func(adviseRow) (float64, bool), higherGood bool) scale {
	var vals []float64
	for _, r := range rows {
		if v, ok := get(r); ok {
			vals = append(vals, v)
		}
	}
	return newScale(vals, higherGood)
}

// measured is a group's figure when it has at least adviseMeasured runs behind
// it, so a "!" figure never shades.
func measured(g map[string]any, key string) (float64, bool) {
	if g == nil {
		return 0, false
	}
	v, k, _ := agg(g, key)
	return v, k >= adviseMeasured
}

func newAdviseScales(rows []adviseRow) adviseScales {
	of := func(pick func(adviseRow) map[string]any, key string) func(adviseRow) (float64, bool) {
		return func(r adviseRow) (float64, bool) { return measured(pick(r), key) }
	}
	repo := func(r adviseRow) map[string]any { return r.repo }
	pooled := func(r adviseRow) map[string]any { return r.pooled }
	return adviseScales{
		repoMerge:   figures(rows, of(repo, "merge_pct"), true),
		pooledMerge: figures(rows, of(pooled, "merge_pct"), true),
		rework:      figures(rows, of(repo, "rework"), false),
		burn:        figures(rows, of(repo, "burn_median"), false),
	}
}

// figure dims a "!" figure and otherwise shades it on sc.
func figure(st style.Style, sc scale, g map[string]any, key, text string) string {
	if strings.HasSuffix(text, "!") {
		return st.Dim(text)
	}
	v, ok := measured(g, key)
	if !ok {
		return text
	}
	return sc.paint(st, v, text)
}
