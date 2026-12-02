package main

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

const catalogDir = "../../coder-observability/catalog"

// The real catalog must load (graph symmetric, SLI shapes complete) and every generated
// dashboard must be valid JSON once Helm actions are removed.
func TestRealCatalogGeneratesValidJSON(t *testing.T) {
	c, err := Load(catalogDir)
	if err != nil {
		t.Fatal(err)
	}
	files, err := Generate(c)
	if err != nil {
		t.Fatal(err)
	}
	helm := regexp.MustCompile(`\{\{.*?\}\}`)
	uids := map[string]bool{}
	n := 0
	for name, content := range files {
		if !strings.HasSuffix(name, ".json.tpl") {
			continue
		}
		n++
		body := helm.ReplaceAllString(content, "")
		var d struct {
			UID    string `json:"uid"`
			Panels []struct {
				ID int `json:"id"`
			} `json:"panels"`
		}
		if err := json.Unmarshal([]byte(body), &d); err != nil {
			t.Fatalf("%s: invalid JSON: %v", name, err)
		}
		if uids[d.UID] {
			t.Errorf("%s: duplicate uid %s", name, d.UID)
		}
		uids[d.UID] = true
		ids := map[int]bool{}
		for _, p := range d.Panels {
			if ids[p.ID] {
				t.Errorf("%s: duplicate panel id %d", name, p.ID)
			}
			ids[p.ID] = true
		}
	}
	if n != len(c.Services)+2 {
		t.Errorf("got %d dashboards, want %d", n, len(c.Services)+2)
	}
	// every dependency tile links to a dashboard that exists
	for _, s := range c.Services {
		for _, d := range s.DependsOn {
			if !uids[c.byName[d].UID] {
				t.Errorf("%s depends on %s but no dashboard generated", s.Name, d)
			}
		}
	}
}

func TestApdexExpr(t *testing.T) {
	g := &Gen{Catalog: &Catalog{}}
	tv := 0.5
	got, err := g.Expr(SLI{Category: "apdex", Histogram: "h", Selector: "", T: &tv})
	if err != nil {
		t.Fatal(err)
	}
	want := `(sum(rate(h_bucket{le=~"0.5"}[$__rate_interval])) + sum(rate(h_bucket{le=~"2|2.0"}[$__rate_interval]))) / 2 / sum(rate(h_count{}[$__rate_interval]))`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestHelmActionsSurviveUnescaped(t *testing.T) {
	g := &Gen{Catalog: &Catalog{Defaults: Defaults{Selectors: map[string]string{"x": `{{ include "a-selector" . }}`}}}}
	q, err := g.expand(`foo{@x@, a="b"}`)
	if err != nil {
		t.Fatal(err)
	}
	out, err := g.Render("d", M{"expr": q})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `{{ include "a-selector" . }}`) || !strings.Contains(out, `a=\"b\"`) {
		t.Errorf("unexpected render:\n%s", out)
	}
}

func TestUnknownPlaceholderFails(t *testing.T) {
	g := &Gen{Catalog: &Catalog{Defaults: Defaults{Selectors: map[string]string{}}}}
	if _, err := g.expand("foo{@nope@}"); err == nil {
		t.Error("expected error")
	}
}

func TestStripComments(t *testing.T) {
	in := `{"a": "x // not a comment", // real
 /* block */ "b": 1}`
	var v map[string]any
	if err := json.Unmarshal(stripComments([]byte(in)), &v); err != nil {
		t.Fatal(err)
	}
	if v["a"] != "x // not a comment" || v["b"] != float64(1) {
		t.Errorf("got %v", v)
	}
}

func TestValidateRejectsBadCatalogs(t *testing.T) {
	ok := func(name string) *Service {
		return &Service{Name: name, UID: "slo-" + name, Tier: "dependency",
			SLIs:          []SLI{{ID: "e", Category: "errors", Bad: "b", Total: "t"}},
			NotApplicable: map[string]string{"apdex": "x", "saturation": "x"}}
	}
	mk := func(ss ...*Service) *Catalog {
		c := &Catalog{byName: map[string]*Service{}, Services: ss}
		for _, s := range ss {
			c.byName[s.Name] = s
		}
		return c
	}
	if err := mk(ok("a")).validate(); err != nil {
		t.Fatalf("valid catalog rejected: %v", err)
	}
	asym, other := ok("a"), ok("b")
	asym.DependsOn = []string{"b"} // b.usedBy lacks a
	unknown := ok("a")
	unknown.DependsOn = []string{"nope"}
	badTier := ok("a")
	badTier.Tier = "weird"
	for name, c := range map[string]*Catalog{
		"empty": mk(), "asymmetric": mk(asym, other), "unknown": mk(unknown), "tier": mk(badTier),
	} {
		if c.validate() == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestApdexToleratingOverride(t *testing.T) {
	g := &Gen{Catalog: &Catalog{}}
	tv, tol := 0.5, 1.0
	got, _ := g.Expr(SLI{Category: "apdex", Histogram: "h", T: &tv, Tolerating: &tol})
	if !strings.Contains(got, `le=~"1|1.0"`) || strings.Contains(got, `"2|2.0"`) {
		t.Errorf("tolerating override ignored: %s", got)
	}
}
