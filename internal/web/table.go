package web

// A small table component shared by the clients, events and logs pages:
// sortable columns, a search box, optional per-column filters, a column
// picker and page-specific options. Its state is kept per user on the
// server (store ui_prefs), so it survives reloads and follows the user
// between browsers.
//
// Two back ends: in-memory rows (clients: ~100 rows, built from live
// informs) and SQL (events, logs: up to millions of rows, filtered and
// sorted by SQLite). The page works without JavaScript (an Apply button);
// static/table.js swaps the table in place as you type.
//
// Filter syntax (per column, and documented in the UI):
//   text      substring, case-insensitive
//   =text     exact match
//   !text     does not contain (!=text: is not)
//   >5 <5 >=5 <=5 =5 5..10   numeric columns
//   <1h >7d   time columns: newer / older than (s, m, h, d)

import (
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

type ColKind int

const (
	KText ColKind = iota
	KNum
	KTime // Cell.Num / SQL value is a timestamp (unix seconds × Col.TimeUnit)
)

type Col struct {
	Key, Label string
	Title      string // header tooltip
	Kind       ColKind
	Default    bool   // shown by default
	Class      string // td class (nowrap, mono, num, small, muted)
	SQL        string // SQL tables: expression for SELECT / ORDER BY (and WHERE unless FilterExpr is set)
	// FilterExpr/FilterWrap: for columns that come from a join, filter on
	// FilterExpr inside FilterWrap (an "x IN (SELECT ... WHERE %s)"
	// subquery over the small table), so counting and filtering millions of
	// rows never needs the join.
	FilterExpr, FilterWrap string
	NoSearch               bool  // leave out of the search box (large text, e.g. JSON detail)
	TimeUnit               int64 // SQL KTime: units per second (1000 for ms); 0 = 1
}

// Cell is one value. Text is what filters and search see (and what is shown
// when HTML is empty); Num/Has drive numeric sorting and filters.
type Cell struct {
	Text string
	HTML template.HTML
	Num  float64
	Has  bool
}

type Row struct {
	Cells map[string]Cell
	Class string
}

// Option is a page-specific control (a select) that is part of the state.
type Option struct {
	Key, Label string
	Choices    [][2]string // value, label
	Default    string
}

type TableDef struct {
	Page        string // ui_prefs key
	Path        string // page URL
	Cols        []Col
	Options     []Option
	DefaultSort string
	DefaultDesc bool
	PageSize    int // 0: no paging
	AutoRefresh int // seconds; 0 = off
	Help        string
}

func (d *TableDef) col(key string) *Col {
	for i := range d.Cols {
		if d.Cols[i].Key == key {
			return &d.Cols[i]
		}
	}
	return nil
}

type TableState struct {
	Sort        string            `json:"sort,omitempty"`
	Desc        bool              `json:"desc,omitempty"`
	Q           string            `json:"q,omitempty"`
	Filters     map[string]string `json:"filters,omitempty"`
	ShowFilters bool              `json:"show_filters,omitempty"`
	Cols        []string          `json:"cols,omitempty"`
	Opts        map[string]string `json:"opts,omitempty"`
	Page        int               `json:"-"`
}

func (d *TableDef) defaults() TableState {
	st := TableState{Sort: d.DefaultSort, Desc: d.DefaultDesc, Filters: map[string]string{}, Opts: map[string]string{}}
	for _, c := range d.Cols {
		if c.Default {
			st.Cols = append(st.Cols, c.Key)
		}
	}
	for _, o := range d.Options {
		st.Opts[o.Key] = o.Default
	}
	return st
}

// normalise drops unknown keys so a stale saved state can't break the page.
func (d *TableDef) normalise(st *TableState) {
	if st.Filters == nil {
		st.Filters = map[string]string{}
	}
	if st.Opts == nil {
		st.Opts = map[string]string{}
	}
	if d.col(st.Sort) == nil {
		st.Sort, st.Desc = d.DefaultSort, d.DefaultDesc
	}
	var cols []string
	seen := map[string]bool{}
	for _, k := range st.Cols {
		if d.col(k) != nil && !seen[k] {
			cols = append(cols, k)
			seen[k] = true
		}
	}
	if len(cols) == 0 {
		cols = d.defaults().Cols
	}
	st.Cols = cols
	for k, v := range st.Filters {
		if d.col(k) == nil || strings.TrimSpace(v) == "" {
			delete(st.Filters, k)
		}
	}
	for _, o := range d.Options {
		ok := false
		for _, c := range o.Choices {
			if c[0] == st.Opts[o.Key] {
				ok = true
			}
		}
		if !ok {
			st.Opts[o.Key] = o.Default
		}
	}
	if st.Page < 0 {
		st.Page = 0
	}
}

// State reads the table state for this request: from the query string when
// the request comes from the table form (t=1, then saved), otherwise from
// the user's saved state.
func (s *Server) tableState(r *http.Request, d *TableDef) TableState {
	ctx, q, user := r.Context(), r.URL.Query(), userOf(r)
	if q.Has("reset") {
		s.st.DeletePref(ctx, user, d.Page)
		st := d.defaults()
		d.normalise(&st)
		return st
	}
	var st TableState
	if q.Get("t") == "1" {
		st = TableState{Sort: q.Get("sort"), Desc: q.Get("desc") == "1", Q: strings.TrimSpace(q.Get("q")),
			ShowFilters: q.Get("filters") == "on", Cols: q["col"], Filters: map[string]string{}, Opts: map[string]string{}}
		for k, v := range q {
			if f, ok := strings.CutPrefix(k, "f."); ok && len(v) > 0 {
				st.Filters[f] = strings.TrimSpace(v[0])
			}
		}
		for _, o := range d.Options {
			st.Opts[o.Key] = q.Get("o." + o.Key)
		}
		d.normalise(&st)
		if err := s.st.PutPref(ctx, user, d.Page, st); err != nil {
			s.log.Warn("save table state", "page", d.Page, "err", err)
		}
	} else if ok, err := s.st.Pref(ctx, user, d.Page, &st); !ok || err != nil {
		st = d.defaults()
	}
	st.Page, _ = strconv.Atoi(q.Get("p"))
	d.normalise(&st)
	return st
}

// ---- filters ----

type filterExpr struct {
	neg   bool
	op    string // "", "=", ">", "<", ">=", "<=", ".."
	text  string
	num   float64
	num2  float64
	isNum bool
}

func parseDur(s string) (float64, bool) {
	if s == "" {
		return 0, false
	}
	unit := map[byte]float64{'s': 1, 'm': 60, 'h': 3600, 'd': 86400}[s[len(s)-1]]
	if unit == 0 {
		return 0, false
	}
	n, err := strconv.ParseFloat(s[:len(s)-1], 64)
	return n * unit, err == nil
}

func parseFilter(c *Col, f string) filterExpr {
	e := filterExpr{}
	f = strings.TrimSpace(f)
	if strings.HasPrefix(f, "!") {
		e.neg, f = true, strings.TrimSpace(f[1:])
	}
	for _, op := range []string{">=", "<=", ">", "<", "="} {
		if strings.HasPrefix(f, op) {
			e.op, f = op, strings.TrimSpace(f[len(op):])
			break
		}
	}
	e.text = strings.ToLower(f)
	switch c.Kind {
	case KNum:
		if a, b, ok := strings.Cut(f, ".."); ok && e.op == "" {
			x, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
			y, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
			if err1 == nil && err2 == nil {
				e.op, e.num, e.num2, e.isNum = "..", x, y, true
			}
		} else if n, err := strconv.ParseFloat(f, 64); err == nil {
			e.num, e.isNum = n, true
			if e.op == "" {
				e.op = "="
			}
		}
	case KTime:
		// "<1h" = newer than an hour ago, ">7d" = older than 7 days.
		if d, ok := parseDur(f); ok && (e.op == "<" || e.op == ">" || e.op == "<=" || e.op == ">=") {
			e.num, e.isNum = d, true
		}
	}
	return e
}

func (e filterExpr) matchCell(c *Col, cell Cell, now time.Time) bool {
	var ok bool
	switch {
	case e.isNum && c.Kind == KTime:
		if !cell.Has {
			return e.neg
		}
		age := float64(now.Unix()) - cell.Num
		ok = cmpNum(e.op, age, e.num, 0)
	case e.isNum:
		if !cell.Has {
			return e.neg
		}
		ok = cmpNum(e.op, cell.Num, e.num, e.num2)
	case e.op == "=":
		ok = strings.ToLower(cell.Text) == e.text
	default:
		ok = strings.Contains(strings.ToLower(cell.Text), e.text)
	}
	return ok != e.neg
}

func cmpNum(op string, v, a, b float64) bool {
	switch op {
	case ">":
		return v > a
	case "<":
		return v < a
	case ">=":
		return v >= a
	case "<=":
		return v <= a
	case "..":
		return v >= a && v <= b
	}
	return v == a
}

// ---- in-memory back end ----

func (d *TableDef) applyRows(st TableState, rows []Row, now time.Time) []Row {
	q := strings.ToLower(st.Q)
	var exprs []struct {
		c *Col
		e filterExpr
	}
	if st.ShowFilters {
		for k, f := range st.Filters {
			c := d.col(k)
			exprs = append(exprs, struct {
				c *Col
				e filterExpr
			}{c, parseFilter(c, f)})
		}
	}
	var out []Row
rows:
	for _, r := range rows {
		for _, x := range exprs {
			if !x.e.matchCell(x.c, r.Cells[x.c.Key], now) {
				continue rows
			}
		}
		if q != "" {
			hit := false
			for _, c := range d.Cols {
				if strings.Contains(strings.ToLower(r.Cells[c.Key].Text), q) {
					hit = true
					break
				}
			}
			if !hit {
				continue
			}
		}
		out = append(out, r)
	}
	sc := d.col(st.Sort)
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i].Cells[sc.Key], out[j].Cells[sc.Key]
		if sc.Kind != KText {
			// Missing values sort last in both directions.
			if a.Has != b.Has {
				return a.Has
			}
			if a.Num != b.Num {
				return (a.Num < b.Num) != st.Desc
			}
			return false
		}
		at, bt := strings.ToLower(a.Text), strings.ToLower(b.Text)
		if (at == "") != (bt == "") {
			return at != ""
		}
		if at != bt {
			return (at < bt) != st.Desc
		}
		return false
	})
	return out
}

// ---- SQL back end ----

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}

// SQLite's LIKE is case-insensitive for ASCII, so LIKE needs no LOWER().

// sqlWhere returns extra WHERE clauses (ANDed, each starting with " AND ")
// and their arguments for the state's filters and search.
func (d *TableDef) sqlWhere(st TableState, now time.Time) (string, []any) {
	var b strings.Builder
	var args []any
	if st.ShowFilters {
		keys := make([]string, 0, len(st.Filters))
		for k := range st.Filters {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			c := d.col(k)
			if c.SQL == "" {
				continue
			}
			e := parseFilter(c, st.Filters[k])
			expr := c.SQL
			if c.FilterExpr != "" {
				expr = c.FilterExpr
			}
			var cond string
			switch {
			case e.isNum && c.Kind == KTime:
				unit := c.TimeUnit
				if unit == 0 {
					unit = 1
				}
				// age op d  <=>  ts (flipped op) now-d
				cut := (float64(now.UnixMilli())/1000 - e.num) * float64(unit)
				flip := map[string]string{"<": ">", ">": "<", "<=": ">=", ">=": "<="}[e.op]
				cond = fmt.Sprintf("%s %s ?", expr, flip)
				args = append(args, int64(cut))
			case e.isNum && e.op == "..":
				cond = fmt.Sprintf("%s BETWEEN ? AND ?", expr)
				args = append(args, e.num, e.num2)
			case e.isNum:
				cond = fmt.Sprintf("%s %s ?", expr, e.op)
				args = append(args, e.num)
			case e.op == "=":
				cond = fmt.Sprintf("LOWER(%s) = ?", expr)
				args = append(args, e.text)
			default:
				cond = fmt.Sprintf("%s LIKE ? ESCAPE '\\'", expr)
				args = append(args, "%"+likeEscape(e.text)+"%")
			}
			if c.FilterWrap != "" {
				cond = fmt.Sprintf(c.FilterWrap, cond)
			}
			if e.neg {
				cond = "NOT (" + cond + ")"
			}
			b.WriteString(" AND (" + cond + ")")
		}
	}
	if st.Q != "" {
		var ors []string
		for _, c := range d.Cols {
			if c.SQL == "" || c.Kind != KText || c.NoSearch {
				continue
			}
			expr := c.SQL
			if c.FilterExpr != "" {
				expr = c.FilterExpr
			}
			cond := fmt.Sprintf("%s LIKE ? ESCAPE '\\'", expr)
			if c.FilterWrap != "" {
				cond = fmt.Sprintf(c.FilterWrap, cond)
			}
			ors = append(ors, cond)
			args = append(args, "%"+likeEscape(strings.ToLower(st.Q))+"%")
		}
		if len(ors) > 0 {
			b.WriteString(" AND (" + strings.Join(ors, " OR ") + ")")
		}
	}
	return b.String(), args
}

func (d *TableDef) sqlOrder(st TableState) string {
	c := d.col(st.Sort)
	dir := "ASC"
	if st.Desc {
		dir = "DESC"
	}
	return fmt.Sprintf(" ORDER BY %s %s", c.SQL, dir)
}

// ---- view ----

type TableView struct {
	Def           *TableDef
	State         TableState
	Visible       []Col
	Rows          []Row
	Count         int // rows after filtering (in-memory) or on this page (SQL)
	Total         int // matching rows overall (-1: unknown)
	From, To      int // 1-based row numbers shown
	Prev          int // page numbers for paging links; -1 = none
	Next          int
	Note          string // shown under the table
	Summary       template.HTML
	ActiveFilters int
}

func (d *TableDef) view(st TableState) *TableView {
	v := &TableView{Def: d, State: st, Prev: -1, Next: -1, Total: -1}
	for _, k := range st.Cols {
		v.Visible = append(v.Visible, *d.col(k))
	}
	for _, f := range st.Filters {
		if f != "" {
			v.ActiveFilters++
		}
	}
	return v
}

// SortLink is the header link for a column: same state, sorted by it.
type SortLink struct {
	Href, Sort, Desc string
	Arrow            string
}

func (v *TableView) SortFor(key string) SortLink {
	st := v.State
	desc := false
	arrow := ""
	if st.Sort == key {
		desc = !st.Desc
		arrow = "▲"
		if st.Desc {
			arrow = "▼"
		}
	} else if c := v.Def.col(key); c != nil && c.Kind != KText {
		desc = true // numbers and times: biggest/newest first
	}
	st.Sort, st.Desc = key, desc
	d := "0"
	if desc {
		d = "1"
	}
	return SortLink{Href: v.Def.Path + "?" + st.query(v.Def, -1).Encode(), Sort: key, Desc: d, Arrow: arrow}
}

func (v *TableView) PageHref(p int) string {
	return v.Def.Path + "?" + v.State.query(v.Def, p).Encode()
}

func (st TableState) query(d *TableDef, page int) url.Values {
	q := url.Values{"t": {"1"}, "sort": {st.Sort}}
	if st.Desc {
		q.Set("desc", "1")
	} else {
		q.Set("desc", "0")
	}
	if st.Q != "" {
		q.Set("q", st.Q)
	}
	if st.ShowFilters {
		q.Set("filters", "on")
	}
	for k, f := range st.Filters {
		q.Set("f."+k, f)
	}
	for _, c := range st.Cols {
		q.Add("col", c)
	}
	for k, o := range st.Opts {
		q.Set("o."+k, o)
	}
	if page > 0 {
		q.Set("p", strconv.Itoa(page))
	}
	return q
}

func (v *TableView) Shown(key string) bool {
	for _, c := range v.State.Cols {
		if c == key {
			return true
		}
	}
	return false
}

func (v *TableView) Filter(key string) string { return v.State.Filters[key] }
func (v *TableView) Opt(key string) string    { return v.State.Opts[key] }

func (r Row) Cell(key string) Cell { return r.Cells[key] }

// renderTable writes the page, or only the table part for table.js.
func (s *Server) renderTable(w http.ResponseWriter, r *http.Request, page string, v *TableView, data map[string]any) {
	if r.URL.Query().Get("partial") == "1" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		if err := s.tmpl[page].ExecuteTemplate(w, "tablebody", v); err != nil {
			s.log.Error("render table", "page", page, "err", err)
		}
		return
	}
	if data == nil {
		data = map[string]any{}
	}
	data["Table"] = v
	s.render(w, r, page, data)
}

// ---- cell helpers ----

func textCell(s string) Cell { return Cell{Text: s} }

func numCell(n float64, text string) Cell { return Cell{Text: text, Num: n, Has: true} }

func linkCell(href, text string) Cell {
	return Cell{Text: text, HTML: template.HTML(`<a href="` + template.HTMLEscapeString(href) + `">` + template.HTMLEscapeString(text) + `</a>`)}
}

func timeCell(unix int64, online bool) Cell {
	if unix == 0 {
		return Cell{Text: ""}
	}
	t := time.Unix(unix, 0)
	text := ago(unix)
	if online {
		text = "now"
	}
	return Cell{Text: text, Num: float64(unix), Has: true,
		HTML: template.HTML(`<span title="` + t.Local().Format("2006-01-02 15:04:05") + `">` + template.HTMLEscapeString(text) + `</span>`)}
}
