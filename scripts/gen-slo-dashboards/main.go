// gen-slo-dashboards renders Grafana SLO dashboards, as Helm template defines, from the
// service catalog in coder-observability/catalog. Run via `make gen/slo`.
//
// Catalog files are JSONC: JSON plus // and /* */ comments (no trailing commas).
package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// ---- catalog model ----

type Defaults struct {
	SLO         struct{ Target float64 }     `json:"slo"`
	Saturation  struct{ Warn, Crit float64 } `json:"saturation"`
	Apdex       struct{ T float64 }          `json:"apdex"`
	Datasources map[string]map[string]string `json:"datasources"`
	Selectors   map[string]string            `json:"selectors"`
	Links       struct {
		Tag         string `json:"tag"`
		OverviewUID string `json:"overviewUid"`
	} `json:"links"`
	Mock struct {
		TitlePrefix string `json:"titlePrefix"`
	} `json:"mock"`
}

type SLI struct {
	ID        string   `json:"id"`
	Category  string   `json:"category"` // errors|apdex|saturation|extra
	Title     string   `json:"title"`
	Bad       string   `json:"bad"`
	Total     string   `json:"total"`
	Histogram string   `json:"histogram"`
	// Gauge is an alternative to Histogram for apdex: a gauge with one series per thing measured
	// (for example per agent). The score is the share of series at or under T, with series up to
	// the tolerating threshold counting half.
	Gauge string `json:"gauge"`
	// Native marks a histogram that Coder also exposes as a Prometheus native histogram. With
	// `global.telemetry.metrics.native_histograms` on, Prometheus stores no `_bucket` series for
	// it, so the apdex is computed with histogram_fraction(); otherwise the classic buckets are
	// used. The choice is made by Helm at render time.
	Native bool `json:"native"`
	Selector  string   `json:"selector"`
	T         *float64 `json:"t"`
	// Tolerating overrides the default 4*T tolerating threshold. It must be a real histogram
	// bucket, so set it when 4*T is not one.
	Tolerating *float64 `json:"tolerating"`
	Used       string   `json:"used"`
	Limit      string   `json:"limit"`
	Query      string   `json:"query"`
	Target     *float64 `json:"target"`
	Threshold  *float64 `json:"threshold"`
	Mock       bool     `json:"mock"`
	Note       string   `json:"note"`
	// Legend is a Grafana legendFormat, e.g. "{{node}}". Without it the legend is shown only for
	// grouped queries (` by (`), where Grafana labels series itself; a bare series would be named
	// after its raw PromQL.
	Legend string `json:"legend"`
	// Unit is a Grafana unit id ("s", "bytes", ...) for extras whose values are not ratios.
	Unit string `json:"unit"`
	// MinRate (per second, on the errors SLI's total) hides the ratio when traffic is below it:
	// a handful of events makes a ratio meaningless, and a false red teaches people to ignore red.
	MinRate *float64 `json:"minRate"`
}

type Link struct {
	Title string `json:"title"`
	URL   string `json:"url"`
}

type Service struct {
	Name        string   `json:"name"`
	Title       string   `json:"title"`
	UID         string   `json:"uid"`
	Tier        string   `json:"tier"`
	Description string   `json:"description"`
	ShortName   string   `json:"shortName"` // tile label; full titles truncate in a 4-wide tile
	DependsOn   []string `json:"dependsOn"`
	UsedBy      []string `json:"usedBy"`
	Loggers     []string `json:"loggers"`
	// LogSelector / LogErrorSelector override the logger-based Loki selectors, for services whose
	// logs are not Coder-formatted (e.g. Kubernetes events).
	LogSelector        string            `json:"logSelector"`
	LogErrorSelector   string            `json:"logErrorSelector"`
	ExistingDashboards []Link            `json:"existingDashboards"`
	Runbook            *string           `json:"runbook"`
	NotApplicable      map[string]string `json:"notApplicable"`
	SLIs               []SLI             `json:"slis"`
	Help               struct {
		What     string   `json:"what"`
		Failures []string `json:"failures"`
		Next     []string `json:"next"`
	} `json:"help"`
}

type Catalog struct {
	Defaults Defaults
	Services []*Service // sorted by name
	byName   map[string]*Service
}

// stripComments removes // and /* */ comments that are outside of strings.
func stripComments(b []byte) []byte {
	var out bytes.Buffer
	inStr := false
	for i := 0; i < len(b); i++ {
		c := b[i]
		switch {
		case inStr:
			out.WriteByte(c)
			if c == '\\' && i+1 < len(b) {
				i++
				out.WriteByte(b[i])
			} else if c == '"' {
				inStr = false
			}
		case c == '"':
			inStr = true
			out.WriteByte(c)
		case c == '/' && i+1 < len(b) && b[i+1] == '/':
			for i < len(b) && b[i] != '\n' {
				i++
			}
			out.WriteByte('\n')
		case c == '/' && i+1 < len(b) && b[i+1] == '*':
			i += 2
			for i+1 < len(b) && !(b[i] == '*' && b[i+1] == '/') {
				i++
			}
			i++
		default:
			out.WriteByte(c)
		}
	}
	return out.Bytes()
}

func readJSONC(path string, v any) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(stripComments(raw)))
	dec.DisallowUnknownFields() // catch typos in the catalog
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// helmAction matches Go-template actions that selectors may contain. They are swapped for
// opaque tokens while building JSON (so encoding/json does not escape their quotes) and
// restored verbatim at the end.
var helmAction = regexp.MustCompile(`\{\{.*?\}\}`)

type Gen struct {
	Catalog *Catalog
	helm    []string
	nextID  int
}

func tokenFor(i int) string { return fmt.Sprintf("⟦H%d⟧", i) }

func (g *Gen) protect(s string) string {
	return helmAction.ReplaceAllStringFunc(s, func(m string) string {
		g.helm = append(g.helm, m)
		return tokenFor(len(g.helm) - 1)
	})
}

// restore swaps tokens back for the original actions. A PromQL brace next to an action
// ("{{{ x }}}") confuses the Helm parser, so such actions get a space of padding; actions
// elsewhere (e.g. inside backticks) are left exactly as written.
func (g *Gen) restore(s string) string {
	for i, h := range g.helm {
		tok := tokenFor(i)
		for {
			at := strings.Index(s, tok)
			if at < 0 {
				break
			}
			end := at + len(tok)
			repl := h
			if at > 0 && s[at-1] == '{' {
				repl = " " + repl
			}
			if end < len(s) && s[end] == '}' {
				repl += " "
			}
			s = s[:at] + repl + s[end:]
		}
	}
	return s
}

func Load(dir string) (*Catalog, error) {
	c := &Catalog{byName: map[string]*Service{}}
	if err := readJSONC(filepath.Join(dir, "_defaults.jsonc"), &c.Defaults); err != nil {
		return nil, err
	}
	files, err := filepath.Glob(filepath.Join(dir, "*", "service.jsonc"))
	if err != nil {
		return nil, err
	}
	for _, f := range files {
		s := &Service{}
		if err := readJSONC(f, s); err != nil {
			return nil, err
		}
		if filepath.Base(filepath.Dir(f)) != s.Name {
			return nil, fmt.Errorf("%s: directory name must equal name %q", f, s.Name)
		}
		if s.UID != "slo-"+s.Name {
			return nil, fmt.Errorf("%s: uid must be slo-%s", f, s.Name)
		}
		c.Services = append(c.Services, s)
		c.byName[s.Name] = s
	}
	sort.Slice(c.Services, func(i, j int) bool { return c.Services[i].Name < c.Services[j].Name })
	return c, c.validate()
}

func contains(xs []string, x string) bool {
	for _, v := range xs {
		if v == x {
			return true
		}
	}
	return false
}

func (c *Catalog) validate() error {
	var errs []string
	if len(c.Services) == 0 {
		errs = append(errs, "no services found")
	}
	for _, s := range c.Services {
		if s.UID == c.Defaults.Links.OverviewUID || s.UID == catalogUID {
			errs = append(errs, fmt.Sprintf("%s: uid %q is reserved for the overview or catalog dashboard", s.Name, s.UID))
		}
	}
	for _, s := range c.Services {
		for _, d := range s.DependsOn {
			o, ok := c.byName[d]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s: dependsOn unknown service %q", s.Name, d))
			} else if !contains(o.UsedBy, s.Name) {
				errs = append(errs, fmt.Sprintf("%s dependsOn %s, but %s.usedBy lacks %s", s.Name, d, d, s.Name))
			}
		}
		for _, u := range s.UsedBy {
			o, ok := c.byName[u]
			if !ok {
				errs = append(errs, fmt.Sprintf("%s: usedBy unknown service %q", s.Name, u))
			} else if !contains(o.DependsOn, s.Name) {
				errs = append(errs, fmt.Sprintf("%s usedBy %s, but %s.dependsOn lacks %s", s.Name, u, u, s.Name))
			}
		}
		if !contains([]string{"hub", "dependency", "platform"}, s.Tier) {
			errs = append(errs, fmt.Sprintf("%s: bad tier %q", s.Name, s.Tier))
		}
		seen := map[string]bool{}
		cats := map[string]bool{}
		for _, l := range s.SLIs {
			if seen[l.ID] {
				errs = append(errs, fmt.Sprintf("%s: duplicate sli id %q", s.Name, l.ID))
			}
			seen[l.ID] = true
			cats[l.Category] = true
			var missing bool
			switch l.Category {
			case "errors":
				missing = l.Bad == "" || l.Total == ""
			case "apdex":
				missing = (l.Histogram == "" && l.Gauge == "") || l.T == nil
			case "saturation":
				missing = l.Used == "" || l.Limit == ""
			case "extra":
				missing = l.Query == ""
			default:
				errs = append(errs, fmt.Sprintf("%s/%s: bad category %q", s.Name, l.ID, l.Category))
			}
			if missing {
				errs = append(errs, fmt.Sprintf("%s/%s: missing fields for category %s", s.Name, l.ID, l.Category))
			}
		}
		for _, k := range []string{"errors", "apdex", "saturation"} {
			if !cats[k] && s.NotApplicable[k] == "" {
				errs = append(errs, fmt.Sprintf("%s: no %s SLI and no notApplicable.%s reason", s.Name, k, k))
			}
		}
		if !cats["errors"] {
			errs = append(errs, fmt.Sprintf("%s: needs an errors SLI (used for status tiles)", s.Name))
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("catalog invalid:\n  %s", strings.Join(errs, "\n  "))
	}
	return nil
}

// ---- query building ----

var placeholder = regexp.MustCompile(`@([a-z]+)@`)

func (g *Gen) expand(s string) (string, error) {
	var err error
	s = g.protect(s) // raw Helm actions written in the catalog, e.g. an if/else on a chart value
	out := placeholder.ReplaceAllStringFunc(s, func(m string) string {
		sel, ok := g.Catalog.Defaults.Selectors[m[1:len(m)-1]]
		if !ok {
			err = fmt.Errorf("unknown selector placeholder %s", m)
			return m
		}
		return g.protect(sel)
	})
	return out, err
}

func le(v float64) string { return strconv.FormatFloat(v, 'g', -1, 64) }

// leRe matches a histogram bucket bound however Prometheus renders it: Prometheus 3 writes
// whole numbers as "30.0", Prometheus 2 as "30".
func leRe(v float64) string {
	if v == math.Trunc(v) {
		return le(v) + "|" + le(v) + ".0"
	}
	return le(v)
}

func (g *Gen) target(l SLI) float64 {
	if l.Target != nil {
		return *l.Target
	}
	return g.Catalog.Defaults.SLO.Target
}

// Expr builds the PromQL for an SLI.
func (g *Gen) Expr(l SLI) (string, error) {
	switch l.Category {
	case "errors":
		bad, err := g.expand(l.Bad)
		if err != nil {
			return "", err
		}
		total, err := g.expand(l.Total)
		if err != nil {
			return "", err
		}
		// A healthy service has no "bad" series at all, which would turn the whole ratio into
		// "no data". `or (total * 0)` supplies a zero for every label set that total has.
		e := fmt.Sprintf("1 - ((%s) or (%s) * 0) / (%s)", bad, total, total)
		if l.MinRate != nil {
			e = fmt.Sprintf("(%s) and on() ((%s) > %s)", e, total, le(*l.MinRate))
		}
		return e, nil
	case "apdex":
		sel, err := g.expand(l.Selector)
		if err != nil {
			return "", err
		}
		if sel != "" {
			sel += ", "
		}
		t := *l.T
		tol := 4 * t
		if l.Tolerating != nil {
			tol = *l.Tolerating
		}
		if l.Gauge != "" {
			// count() of an empty vector is no data, so each side gets an `or vector(0)`.
			c := func(v float64) string {
				return fmt.Sprintf("(count(%s{%s} <= %s) or vector(0))", l.Gauge, strings.TrimSuffix(sel, ", "), le(v))
			}
			return fmt.Sprintf("(%s + %s) / 2 / count(%s{%s})", c(t), c(tol), l.Gauge, strings.TrimSuffix(sel, ", ")), nil
		}
		b := func(v float64) string {
			return fmt.Sprintf(`sum(rate(%s_bucket{%sle=~"%s"}[$__rate_interval]))`, l.Histogram, sel, leRe(v))
		}
		cnt := fmt.Sprintf(`sum(rate(%s_count{%s}[$__rate_interval]))`, l.Histogram, strings.TrimSuffix(sel, ", "))
		classic := fmt.Sprintf("(%s + %s) / 2 / %s", b(t), b(tol), cnt)
		if !l.Native {
			return classic, nil
		}
		nat := func(v float64) string {
			return fmt.Sprintf("histogram_fraction(0, %s, sum(rate(%s{%s}[$__rate_interval])))", le(v), l.Histogram, strings.TrimSuffix(sel, ", "))
		}
		return g.protect("{{ if .Values.global.telemetry.metrics.native_histograms }}") +
			fmt.Sprintf("(%s + %s) / 2", nat(t), nat(tol)) +
			g.protect("{{ else }}") + classic + g.protect("{{ end }}"), nil
	case "saturation":
		used, err := g.expand(l.Used)
		if err != nil {
			return "", err
		}
		limit, err := g.expand(l.Limit)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("(%s) / (%s)", used, limit), nil
	}
	return g.expand(l.Query)
}

// ---- panel building ----

type M = map[string]any

func (g *Gen) id() int { g.nextID++; return g.nextID }

func gridPos(x, y, w, h int) M { return M{"x": x, "y": y, "w": w, "h": h} }

func (g *Gen) ds(mock bool) M {
	k := "prometheus"
	if mock {
		k = "testdata"
	}
	d := g.Catalog.Defaults.Datasources[k]
	return M{"type": d["type"], "uid": d["uid"]}
}

func (g *Gen) mockTarget(l SLI) M {
	t := M{"refId": "A", "datasource": g.ds(true), "scenarioId": "random_walk", "seriesCount": 1}
	switch l.Category {
	case "errors", "apdex":
		t["startValue"], t["min"], t["max"], t["spread"], t["noise"] = 0.998, 0.99, 1, 0.001, 0.0005
	case "saturation":
		t["startValue"], t["min"], t["max"], t["spread"], t["noise"] = 0.5, 0.2, 0.9, 0.05, 0.01
	default:
		t["startValue"], t["min"], t["max"], t["spread"], t["noise"] = 0.5, 0, 1, 0.1, 0.02
	}
	return t
}

func (g *Gen) thresholds(l SLI) (steps []M, style string) {
	d := g.Catalog.Defaults
	switch l.Category {
	case "errors", "apdex":
		return []M{{"color": "red", "value": nil}, {"color": "green", "value": g.target(l)}}, "dashed"
	case "saturation":
		return []M{{"color": "green", "value": nil}, {"color": "orange", "value": d.Saturation.Warn}, {"color": "red", "value": d.Saturation.Crit}}, "dashed"
	}
	if l.Threshold != nil {
		// Extras have no inherent direction; this is a plain reference line.
		return []M{{"color": "text", "value": nil}, {"color": "yellow", "value": *l.Threshold}}, "dashed"
	}
	return []M{{"color": "text", "value": nil}}, "off"
}

// thresholdLine is a constant series drawn on an SLI panel so the legend can name it.
type thresholdLine struct {
	name  string
	value float64
	color string
}

func (g *Gen) thresholdLines(l SLI) []thresholdLine {
	d := g.Catalog.Defaults
	switch l.Category {
	case "errors", "apdex":
		return []thresholdLine{{"threshold", g.target(l), "orange"}}
	case "saturation":
		return []thresholdLine{{"warn", d.Saturation.Warn, "orange"}, {"critical", d.Saturation.Crit, "red"}}
	}
	if l.Threshold != nil {
		return []thresholdLine{{"threshold", *l.Threshold, "orange"}}
	}
	return nil
}

func (g *Gen) sliPanel(l SLI, x, y, w, h int) (M, error) {
	expr, err := g.Expr(l)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", l.ID, err)
	}
	title := l.Title
	desc := l.Note
	if l.Mock {
		title = g.Catalog.Defaults.Mock.TitlePrefix + title
		if desc != "" {
			desc += "\n\n"
		}
		desc += "MOCK: synthetic data until the source is wired up. Real query:\n" + expr
	}
	switch l.Category {
	case "errors", "apdex":
		desc = fmt.Sprintf("SLO target %s. %s", pct(g.target(l)), desc)
	case "saturation":
		d := g.Catalog.Defaults.Saturation
		desc = fmt.Sprintf("Warn at %s, critical at %s. %s", pct(d.Warn), pct(d.Crit), desc)
	}
	// A single unlabelled series is called "actual" so the legend reads "actual" and "threshold"
	// rather than the query text.
	target := M{"refId": "A", "datasource": g.ds(l.Mock), "expr": expr, "legendFormat": "actual", "range": true}
	if l.Legend != "" {
		// Grafana's {{label}} syntax would be parsed by Helm; emit it as a Helm raw-string literal.
		target["legendFormat"] = "{{`" + l.Legend + "`}}"
	} else if strings.Contains(expr, " by (") || strings.Contains(expr, " by(") {
		target["legendFormat"] = "__auto"
	}
	targets := []M{target}
	if l.Mock {
		target = g.mockTarget(l)
		target["alias"] = "actual"
		targets = []M{target}
	}
	steps, style := g.thresholds(l)
	overrides := []any{}
	if !l.Mock {
		// Thresholds are drawn as their own constant series so the legend can name them and show their value.
		// Mock panels keep the plain dashed threshold line.
		refs := g.thresholdLines(l)
		for i, tl := range refs {
			targets = append(targets, M{"refId": string(rune('B' + i)), "datasource": g.ds(false), "expr": fmt.Sprintf("vector(%s)", strconv.FormatFloat(tl.value, 'f', -1, 64)), "legendFormat": tl.name, "range": true})
			overrides = append(overrides, M{
				"matcher": M{"id": "byName", "options": tl.name},
				"properties": []M{
					{"id": "color", "value": M{"mode": "fixed", "fixedColor": tl.color}},
					{"id": "custom.lineStyle", "value": M{"fill": "dash", "dash": []int{10, 10}}},
					{"id": "custom.lineWidth", "value": 1},
				},
			})
		}
		if len(refs) > 0 {
			style = "off"
		}
	}
	defaults := M{
		"color":      M{"mode": "palette-classic"},
		"custom":     M{"drawStyle": "line", "lineWidth": 2, "fillOpacity": 0, "showPoints": "never", "thresholdsStyle": M{"mode": style}},
		"thresholds": M{"mode": "absolute", "steps": steps},
	}
	if l.Unit != "" {
		defaults["unit"] = l.Unit
	}
	switch l.Category {
	case "errors", "apdex":
		defaults["unit"], defaults["softMin"], defaults["max"] = "percentunit", 0.99, 1
	case "saturation":
		defaults["unit"], defaults["min"], defaults["max"] = "percentunit", 0, 1
	}
	return M{
		"id": g.id(), "type": "timeseries", "title": strings.TrimSpace(title), "description": strings.TrimSpace(desc),
		"gridPos": gridPos(x, y, w, h), "datasource": g.ds(l.Mock),
		"fieldConfig": M{"defaults": defaults, "overrides": overrides},
		"options": M{
			// Only the latest value; Grafana's default also adds min and max columns.
			"legend":  M{"displayMode": "table", "placement": "bottom", "showLegend": true, "calcs": []string{"lastNotNull"}},
			"tooltip": M{"mode": "multi", "sort": "none"},
		},
		"targets": targets,
	}, nil
}

func pct(v float64) string { return strconv.FormatFloat(v*100, 'f', -1, 64) + "%" }

// noData is a value mapping that shows missing data in grey instead of the red "below target" colour.
// It is transparent so an empty state recedes: only real values (green) and breaches (red) carry colour.
func noData(text string) M {
	return M{"type": "special", "options": M{"match": "null+nan", "result": M{"text": text, "color": "transparent"}}}
}

// logSelector is the Loki selector for a service's loggers, or "" if it has none.
func logSelector(s *Service) string {
	if s.LogSelector != "" {
		return s.LogSelector
	}
	if len(s.Loggers) == 0 {
		return ""
	}
	return `{logger=~".*(` + strings.Join(s.Loggers, "|") + `).*"}`
}

// logErrSelector is logSelector narrowed to errors (warnings, for custom selectors).
func logErrSelector(s *Service) string {
	if s.LogErrorSelector != "" {
		return s.LogErrorSelector
	}
	return `{logger=~".*(` + strings.Join(s.Loggers, "|") + `).*", level=~"(?i)err.*"}`
}

// exploreURL opens a Loki query in Grafana Explore for the last hour.
func exploreURL(expr string) string {
	panes, _ := json.Marshal(M{"a": M{
		"datasource": "loki",
		"queries":    []M{{"refId": "A", "expr": expr, "queryType": "range", "datasource": M{"type": "loki", "uid": "loki"}}},
		"range":      M{"from": "now-1h", "to": "now"},
	}})
	return "/explore?schemaVersion=1&orgId=1&panes=" + url.QueryEscape(string(panes))
}

// dot is a small coloured status dot for a service, driven like its tile.
func (g *Gen) dot(s *Service, x, y, w, h int) (M, error) {
	p, err := g.tile(s, x, y, w, h, 0)
	if err != nil {
		return nil, err
	}
	p["title"] = ""
	p["description"] = "Status of " + s.Title + ": green meets the SLO target, red is below it, grey has no data."
	p["transparent"] = true
	fc := p["fieldConfig"].(M)["defaults"].(M)
	fc["mappings"] = []M{noData("○"), {"type": "range", "options": M{"from": -1e9, "to": 1e9, "result": M{"text": "●"}}}}
	fc["noValue"] = "○"
	p["options"].(M)["colorMode"] = "value"
	p["options"].(M)["textSize"] = M{"valueSize": 40}
	return p, nil
}

// tile is a status stat for a service, driven by its first errors SLI, linking to its dashboard.
func (g *Gen) tile(s *Service, x, y, w, h, decimals int) (M, error) {
	var l SLI
	for _, c := range s.SLIs {
		if c.Category == "errors" {
			l = c
			break
		}
	}
	expr, err := g.Expr(l)
	if err != nil {
		return nil, err
	}
	title := s.Title
	if s.ShortName != "" {
		title = s.ShortName
	}
	desc := s.Title + ". Success ratio: " + l.Title + ". Red when below the SLO target of " + pct(g.target(l)) + ". Click to open."
	target := M{"refId": "A", "datasource": g.ds(l.Mock), "expr": "min(" + strings.NewReplacer("$__interval", "$__range", "$__rate_interval", "$__range").Replace(expr) + ")", "instant": true, "range": false}
	if l.Mock {
		title = g.Catalog.Defaults.Mock.TitlePrefix + title
		target = g.mockTarget(l)
		desc += "\n\nMOCK: synthetic until wired up."
	}
	defaults := M{
		"unit": "percentunit", "noValue": "n/a",
		"mappings": []M{noData("n/a")},
		"color":    M{"mode": "thresholds"},
		// semi-dark variants keep white text readable on both themes
		"thresholds": M{"mode": "absolute", "steps": []M{{"color": "semi-dark-red", "value": nil}, {"color": "semi-dark-green", "value": g.target(l)}}},
		"links":      []M{{"title": "Open " + s.Title, "url": "/d/" + s.UID + "?${__url_time_range}"}},
	}
	if decimals >= 0 { // negative: Grafana's automatic precision, so 100 stays "100%" and 99.4 shows "99.4%"
		defaults["decimals"] = decimals
	}
	return M{
		"id": g.id(), "type": "stat", "title": title, "description": desc,
		"gridPos": gridPos(x, y, w, h), "datasource": g.ds(l.Mock),
		"fieldConfig": M{"defaults": defaults, "overrides": []any{}},
		"options": M{
			"colorMode": "background", "graphMode": "none", "justifyMode": "center", "textMode": "value",
			"reduceOptions": M{"calcs": []string{"lastNotNull"}, "fields": "", "values": false},
		},
		"targets": []M{target},
	}, nil
}

func (g *Gen) row(title string, y int) M {
	return M{"id": g.id(), "type": "row", "title": title, "collapsed": false, "gridPos": gridPos(0, y, 24, 1), "panels": []any{}}
}

func (g *Gen) text(title, md string, x, y, w, h int) M {
	return M{
		"id": g.id(), "type": "text", "title": title, "gridPos": gridPos(x, y, w, h),
		"options": M{"mode": "markdown", "content": md},
	}
}

func (g *Gen) tiles(svcs []*Service, y, decimals int) ([]M, int, error) {
	var out []M
	const w, h, perRow = 4, 3, 6
	for i, s := range svcs {
		p, err := g.tile(s, (i%perRow)*w, y+(i/perRow)*h, w, h, decimals)
		if err != nil {
			return nil, 0, fmt.Errorf("%s: %w", s.Name, err)
		}
		out = append(out, p)
	}
	return out, (len(svcs) + perRow - 1) / perRow * h, nil
}

func (g *Gen) link(name string) string {
	return fmt.Sprintf("[%s](/d/%s?${__url_time_range})", g.Catalog.byName[name].Title, g.Catalog.byName[name].UID)
}

func (g *Gen) helpMarkdown(s *Service) string {
	var b strings.Builder
	// Orientation first (what this is and its target), then what to do, what it touches and what failure looks like.
	b.WriteString(g.aboutMarkdown(s))
	b.WriteString("### Next step\n")
	for _, n := range s.Help.Next {
		b.WriteString("- " + n + "\n")
	}
	linkList := func(label string, names []string) {
		var ls []string
		for _, d := range names {
			ls = append(ls, g.link(d))
		}
		b.WriteString("\n**" + label + ":** " + strings.Join(ls, ", ") + "\n")
	}
	if len(s.DependsOn) > 0 {
		linkList("Depends on", s.DependsOn)
	}
	if len(s.UsedBy) > 0 {
		linkList("Affects", s.UsedBy)
	}
	if sel := logSelector(s); sel != "" {
		fmt.Fprintf(&b, "\n**Logs:** [all](%s), [errors only](%s)\n", exploreURL(sel), exploreURL(logErrSelector(s)))
	}
	if len(s.ExistingDashboards) > 0 {
		var ls []string
		for _, d := range s.ExistingDashboards {
			ls = append(ls, fmt.Sprintf("[%s](%s?${__url_time_range})", d.Title, d.URL))
		}
		b.WriteString("\n**Deep dives:** " + strings.Join(ls, ", ") + "\n")
	}
	if s.Runbook != nil {
		b.WriteString("\n**Runbook:** `runbooks/" + *s.Runbook + ".md`\n")
	}
	if len(s.Help.Failures) > 0 {
		b.WriteString("\n### What failure looks like\n")
		for _, f := range s.Help.Failures {
			b.WriteString("- " + f + "\n")
		}
	}
	return b.String()
}

// aboutMarkdown opens the Guide: what the service is, the SLO target and what is not covered.
func (g *Gen) aboutMarkdown(s *Service) string {
	var b strings.Builder
	b.WriteString("### What you are looking at\n")
	fmt.Fprintf(&b, "%s\n\n%s\n\n", s.Description, s.Help.What)
	fmt.Fprintf(&b, "SLO target **%s**.\n\n", pct(g.Catalog.Defaults.SLO.Target))
	for _, k := range []string{"errors", "apdex", "saturation"} {
		if r := s.NotApplicable[k]; r != "" {
			fmt.Fprintf(&b, "- **%s**: n/a. %s\n", k, r)
		}
	}
	for _, l := range s.SLIs {
		if l.Mock {
			b.WriteString("\nPanels marked **[MOCK]** show synthetic data; the source is not scraped yet.\n")
			break
		}
	}
	b.WriteString("\n")
	return b.String()
}

// guideRows estimates how many grid rows the Guide needs so it never scrolls inside the page.
// Measured on Grafana 11: ~46 characters fit on a line in an 8-wide panel (~140 in a 24-wide one), and a
// grid row holds about 1.7 lines.
func guideRows(md string, perLine int) int {
	lines := 0
	for _, l := range strings.Split(md, "\n") {
		l = regexp.MustCompile(`\]\([^)]*\)`).ReplaceAllString(l, "]") // links render as their text only
		lines += (len(l) + perLine - 1) / perLine
		if l == "" {
			lines++
		}
	}
	return int(float64(lines)/1.7) + 2
}

// ---- dashboards ----

const catalogUID = "slo-catalog"

func (g *Gen) dashboardBase(title, uid string, tags []string, panels []M, vars []M, extra ...M) M {
	d := g.Catalog.Defaults
	return M{
		"annotations": M{"list": []M{{
			"builtIn": 1, "datasource": M{"type": "grafana", "uid": "-- Grafana --"}, "enable": true,
			"hide": true, "iconColor": "rgba(0, 211, 255, 1)", "name": "Annotations & Alerts",
			"type": "dashboard",
		}}},
		"editable": true, "graphTooltip": 1, "fiscalYearStartMonth": 0, "weekStart": "",
		"links": append([]M{
			{"type": "link", "title": "SLO Overview", "url": "/d/" + d.Links.OverviewUID, "keepTime": true, "icon": "dashboard"},
			{"type": "link", "title": "Service catalog", "url": "/d/" + catalogUID, "keepTime": true, "icon": "apps"},
			{"type": "dashboards", "title": "All SLO dashboards", "tags": []string{d.Links.Tag}, "asDropdown": true, "includeVars": true, "keepTime": true},
		}, extra...),
		"panels": panels, "schemaVersion": 39, "tags": tags,
		"templating": M{"list": vars},
		"time":       M{"from": "now-⟦RANGE⟧", "to": "now"},
		"refresh":    "⟦REFRESH⟧",
		"timepicker": M{}, "timezone": "browser", "title": title, "uid": uid, "version": 1,
	}
}

func (g *Gen) Service(s *Service) (M, error) {
	g.nextID = 0
	var panels []M
	y := 0
	// Breadcrumb: Grafana's own one is folder-based and truncates the service name.
	tier := map[string]string{"hub": "Control plane", "dependency": "Dependencies", "platform": "Platform"}[s.Tier]
	bc := g.text("", fmt.Sprintf("[SLO Overview](/d/%s?${__url_time_range}) › %s › **%s**",
		g.Catalog.Defaults.Links.OverviewUID, tier, s.Title), 0, y, 24, 2)
	bc["transparent"] = true
	panels = append(panels, bc)
	y += 2
	if len(s.DependsOn) > 0 {
		panels = append(panels, g.row("Dependency health: click a tile to open that service", y))
		y++
		var deps []*Service
		for _, d := range s.DependsOn {
			deps = append(deps, g.Catalog.byName[d])
		}
		ts, h, err := g.tiles(deps, y, -1)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			panels = append(panels, t)
		}
		y += h
	}
	panels = append(panels, g.row("Service level indicators", y))
	y++
	// charts flow two-per-row in the left two thirds; the guide sits on the right.
	// A row is taller when one of its charts has a three-line legend (actual, warn, critical).
	const cw, shortH, tallH = 8, 8, 10
	chartRows := 0
	for i := 0; i < len(s.SLIs); i += 2 {
		h := shortH
		for _, l := range s.SLIs[i:min(i+2, len(s.SLIs))] {
			if l.Category == "saturation" && !l.Mock {
				h = tallH
			}
		}
		for j, l := range s.SLIs[i:min(i+2, len(s.SLIs))] {
			p, err := g.sliPanel(l, j*cw, y+chartRows, cw, h)
			if err != nil {
				return nil, err
			}
			panels = append(panels, p)
		}
		chartRows += h
	}
	// The Guide is as tall as its text (up to guideMaxRows, then it scrolls inside the panel); it does not
	// stretch down the whole chart column. The logs start below whichever column is longer.
	const guideMaxRows = 32
	guide := g.helpMarkdown(s)
	guideH := min(max(guideRows(guide, 46), 2*shortH), guideMaxRows)
	panels = append(panels, g.text("Guide", guide, 16, y, 8, guideH))
	y += max(chartRows, guideH)

	var vars []M
	panels = append(panels, g.row("Logs", y))
	y++
	if sel := logSelector(s); sel != "" {
		// $search is a free-text filter box; empty matches every line.
		title := "Logs: " + strings.Join(s.Loggers, ", ")
		if s.LogSelector != "" {
			title = "Logs: " + s.Title
		} else {
			sel = "{logger=~\".*(" + strings.Join(s.Loggers, "|") + ").*\", level=~\"(?i)$level\"}"
		}
		sel += ` |~ "(?i)$search"`
		loki := M{"type": g.Catalog.Defaults.Datasources["loki"]["type"], "uid": g.Catalog.Defaults.Datasources["loki"]["uid"]}
		panels = append(panels, M{
			"id": g.id(), "type": "logs", "title": title,
			"gridPos": gridPos(0, y, 24, 10), "datasource": loki,
			// Coder lines already start with their own UTC timestamp; Grafana's would repeat it in browser time.
			"options": M{"showTime": false, "wrapLogMessage": true, "sortOrder": "Descending", "enableLogDetails": true},
			"targets": []M{{"refId": "A", "datasource": loki, "expr": sel, "queryType": "range"}},
		})
		y += 10
		vars = append(vars, M{"type": "textbox", "name": "search", "label": "Search logs", "query": "", "current": M{"text": "", "value": ""}})
		if s.LogSelector == "" {
			vars = append(vars, M{
				"type": "custom", "name": "level", "label": "Log level", "includeAll": true, "allValue": ".*",
				"query":   "Error : err.*,Warn : warn.*,Info : info.*,Debug : debu.*",
				"current": M{"text": "All", "value": "$__all"}, "multi": false,
			})
		}
	} else {
		panels = append(panels, g.text("Logs", "No logs ship to Loki for this service yet. See docs/log-ingestion.md for how to bring them in, or use the provider's console.", 0, y, 24, 3))
		y += 3
	}
	var extra []M
	if sel := logSelector(s); sel != "" {
		extra = append(extra, M{"type": "link", "title": "Logs in Explore", "url": exploreURL(sel), "targetBlank": true, "icon": "doc"})
	}
	return g.dashboardBase("SLO: "+s.Title, s.UID, []string{g.Catalog.Defaults.Links.Tag, s.Tier}, panels, vars, extra...), nil
}

func (g *Gen) Overview() (M, error) {
	g.nextID = 0
	var panels []M
	y := 0
	for _, tier := range []struct{ key, title string }{
		{"hub", "Control plane"}, {"dependency", "Dependencies"}, {"platform", "Platform"},
	} {
		var svcs []*Service
		for _, s := range g.Catalog.Services {
			if s.Tier == tier.key {
				svcs = append(svcs, s)
			}
		}
		if len(svcs) == 0 {
			continue
		}
		panels = append(panels, g.row(tier.title+": click a tile to open that service", y))
		y++
		ts, h, err := g.tiles(svcs, y, -1)
		if err != nil {
			return nil, err
		}
		for _, t := range ts {
			panels = append(panels, t)
		}
		y += h
	}
	panels = append(panels, g.row("Logs: click a link to open it in Explore", y))
	y++
	var ls []string
	ls = append(ls, fmt.Sprintf("- [All Coder errors](%s)", exploreURL(`{logger=~".+", level=~"(?i)err.*"}`)))
	for _, s := range g.Catalog.Services {
		if sel := logSelector(s); sel != "" {
			ls = append(ls, fmt.Sprintf("- %s: [all](%s), [errors](%s)", s.Title, exploreURL(sel),
				exploreURL(logErrSelector(s))))
		}
	}
	panels = append(panels, g.text("Logs", strings.Join(ls, "\n"), 0, y, 24, len(ls)+1))
	return g.dashboardBase("SLO: Overview", g.Catalog.Defaults.Links.OverviewUID, []string{g.Catalog.Defaults.Links.Tag, "overview"}, panels, nil), nil
}

// CatalogBoard lists every service with a status dot, grouped by tier.
func (g *Gen) CatalogBoard() (M, error) {
	g.nextID = 0
	var panels []M
	y := 0
	for _, tier := range []struct{ key, title string }{
		{"hub", "Control plane"}, {"dependency", "Dependencies"}, {"platform", "Platform"},
	} {
		var svcs []*Service
		for _, s := range g.Catalog.Services {
			if s.Tier == tier.key {
				svcs = append(svcs, s)
			}
		}
		if len(svcs) == 0 {
			continue
		}
		panels = append(panels, g.row(tier.title, y))
		y++
		const rowH = 5
		for i, s := range svcs {
			x := (i % 2) * 12
			d, err := g.dot(s, x, y+(i/2)*rowH, 2, rowH)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", s.Name, err)
			}
			var b strings.Builder
			desc, _, _ := strings.Cut(s.Description, ". ")
			fmt.Fprintf(&b, "**%s**  \n%s", g.link(s.Name), strings.TrimSuffix(desc, "."))
			if len(s.DependsOn) > 0 {
				var deps []string
				for _, n := range s.DependsOn {
					deps = append(deps, g.link(n))
				}
				fmt.Fprintf(&b, "  \nDepends on: %s", strings.Join(deps, ", "))
			}
			if sel := logSelector(s); sel != "" {
				fmt.Fprintf(&b, "  \n[Logs](%s)", exploreURL(sel))
			}
			t := g.text("", b.String(), x+2, y+(i/2)*rowH, 10, rowH)
			t["transparent"] = true
			panels = append(panels, d, t)
		}
		y += (len(svcs) + 1) / 2 * rowH
	}
	return g.dashboardBase("SLO: Service catalog", catalogUID, []string{g.Catalog.Defaults.Links.Tag, "catalog"}, panels, nil), nil
}

// ---- output ----

const header = "{{- /* Code generated by scripts/gen-slo-dashboards from coder-observability/catalog. DO NOT EDIT. */ -}}\n"

// Render marshals a dashboard to its Helm template define, restoring Helm actions.
func (g *Gen) Render(defineName string, d M) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(d); err != nil {
		return "", err
	}
	body := g.restore(buf.String())
	body = strings.ReplaceAll(body, "⟦RANGE⟧", `{{- include "dashboard-range" . -}}`)
	body = strings.ReplaceAll(body, "⟦REFRESH⟧", `{{- include "dashboard-refresh" . -}}`)
	return header + `{{ define "` + defineName + `" }}` + "\n" + strings.TrimSpace(body) + "\n{{ end }}\n", nil
}

func configMap(names []string) string {
	var b strings.Builder
	b.WriteString(header)
	b.WriteString("{{- if .Values.global.dashboards.enabled }}\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: coder-dashboard-slo\n  namespace: {{ .Release.Namespace }}\n  {{- with .Values.global.dashboards.labels }}\n  labels: {{- toYaml . | nindent 4 }}\n  {{- end }}\ndata:\n")
	for _, n := range names {
		fmt.Fprintf(&b, "  %s.json: |- {{- include \"%s-dashboard.json\" . | trim | nindent 4 }}\n", n, n)
	}
	b.WriteString("{{- end }}\n")
	return b.String()
}

// maxBytes keeps the single shared ConfigMap under the 1MiB object limit with headroom.
const maxBytes = 900_000

// Generate returns relative path -> content for the whole catalog.
func Generate(c *Catalog) (map[string]string, error) {
	g := &Gen{Catalog: c}
	out := map[string]string{}
	var names []string
	total := 0
	add := func(name string, d M, err error) error {
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		s, err := g.Render(name+"-dashboard.json", d)
		if err != nil {
			return err
		}
		out["_"+strings.TrimPrefix(name, "slo-")+".json.tpl"] = s
		names = append(names, name)
		total += len(s)
		return nil
	}
	d, err := g.Overview()
	if err := add("slo-overview", d, err); err != nil {
		return nil, err
	}
	d, err = g.CatalogBoard()
	if err := add(catalogUID, d, err); err != nil {
		return nil, err
	}
	for _, s := range c.Services {
		d, err := g.Service(s)
		if err := add(s.UID, d, err); err != nil {
			return nil, err
		}
	}
	if total > maxBytes {
		return nil, fmt.Errorf("generated dashboards total %d bytes, over %d: split the ConfigMap", total, maxBytes)
	}
	out["configmap-dashboards-slo.yaml"] = configMap(names)
	return out, nil
}

func main() {
	catalog := flag.String("catalog", "coder-observability/catalog", "catalog directory")
	outDir := flag.String("out", "coder-observability/templates/dashboards/slo", "output directory")
	flag.Parse()
	c, err := Load(*catalog)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	files, err := Generate(c)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	// drop outputs for services that left the catalog
	old, _ := filepath.Glob(filepath.Join(*outDir, "_*.json.tpl"))
	for _, f := range old {
		if _, ok := files[filepath.Base(f)]; !ok {
			os.Remove(f)
		}
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(*outDir, name), []byte(content), 0o644); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	fmt.Printf("generated %d dashboards\n", len(files)-1)
}
