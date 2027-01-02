/*
Copyright © contributors to CloudNativePG, established as
CloudNativePG a Series of LF Projects, LLC.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.

SPDX-License-Identifier: Apache-2.0
*/

// gemara-docs renders the Gemara threat and capability catalogs kept in
// .github/ as a single human-readable Markdown page for the documentation.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v4"
)

type mappingRef struct {
	ID          string `yaml:"id"`
	Title       string `yaml:"title"`
	Version     string `yaml:"version"`
	URL         string `yaml:"url"`
	Description string `yaml:"description"`
}

type metadata struct {
	ID          string       `yaml:"id"`
	Version     string       `yaml:"version"`
	GemaraVer   string       `yaml:"gemara-version"`
	Description string       `yaml:"description"`
	Mappings    []mappingRef `yaml:"mapping-references"`
}

type group struct {
	ID          string `yaml:"id"`
	Title       string `yaml:"title"`
	Description string `yaml:"description"`
}

type entry struct {
	ReferenceID string `yaml:"reference-id"`
	Remarks     string `yaml:"remarks"`
}

type importRef struct {
	ReferenceID string  `yaml:"reference-id"`
	Entries     []entry `yaml:"entries"`
}

type mapping struct {
	ReferenceID string  `yaml:"reference-id"`
	Entries     []entry `yaml:"entries"`
}

type item struct {
	ID           string    `yaml:"id"`
	Title        string    `yaml:"title"`
	Group        string    `yaml:"group"`
	Description  string    `yaml:"description"`
	Capabilities []mapping `yaml:"capabilities"`
}

type catalog struct {
	Title        string      `yaml:"title"`
	Metadata     metadata    `yaml:"metadata"`
	Groups       []group     `yaml:"groups"`
	Imports      []importRef `yaml:"imports"`
	Threats      []item      `yaml:"threats"`
	Capabilities []item      `yaml:"capabilities"`
}

func load(path string) (*catalog, error) {
	data, err := os.ReadFile(path) // #nosec G304 -- developer tool, path from flags
	if err != nil {
		return nil, err
	}
	var c catalog
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &c, nil
}

var (
	codeSpan = regexp.MustCompile("`[^`]*`")
	space    = regexp.MustCompile(`\s+`)
	snake    = regexp.MustCompile(`\b[a-z][a-z0-9]*(?:_[a-z0-9]+)+(?:\.[a-z0-9_]+)*\b`)
)

// inline collapses whitespace and escapes characters that MDX would
// interpret, leaving code spans untouched.
func inline(s string) string {
	s = strings.TrimSpace(space.ReplaceAllString(s, " "))
	spans := codeSpan.FindAllStringIndex(s, -1)
	var b strings.Builder
	last := 0
	esc := strings.NewReplacer("<", "&lt;", ">", "&gt;", "{", "\\{", "}", "\\}")
	for _, sp := range spans {
		b.WriteString(plain(s[last:sp[0]], esc))
		b.WriteString(s[sp[0]:sp[1]])
		last = sp[1]
	}
	b.WriteString(plain(s[last:], esc))
	return b.String()
}

// plain escapes text outside code spans and puts snake_case identifiers,
// such as PostgreSQL parameters and file names, in code spans.
func plain(s string, esc *strings.Replacer) string {
	return snake.ReplaceAllString(esc.Replace(s), "`$0`")
}

// paragraphs renders a YAML block scalar as Markdown paragraphs.
func paragraphs(s string) string {
	var out []string
	for _, p := range strings.Split(strings.TrimSpace(s), "\n\n") {
		if p = inline(p); p != "" {
			out = append(out, p)
		}
	}
	return strings.Join(out, "\n\n")
}

// splitRemarks splits an imported entry's remarks into the title of the
// imported item and the CloudNativePG-specific text, following the
// "Title: text" convention used by the catalogs.
func splitRemarks(r string) (title, body string) {
	r = strings.TrimSpace(space.ReplaceAllString(r, " "))
	if i := strings.Index(r, ": "); i > 0 && i < 100 {
		body = strings.TrimSpace(r[i+2:])
		return r[:i], strings.ToUpper(body[:1]) + body[1:]
	}
	return r, ""
}

func anchor(id string) string { return strings.ToLower(strings.ReplaceAll(id, ".", "-")) }

func groupTitle(c *catalog, id string) string {
	for _, g := range c.Groups {
		if g.ID == id {
			return g.Title
		}
	}
	return id
}

func importTitles(c *catalog) map[string]string {
	m := map[string]string{}
	for _, imp := range c.Imports {
		for _, e := range imp.Entries {
			t, _ := splitRemarks(e.Remarks)
			m[e.ReferenceID] = t
		}
	}
	return m
}

func main() {
	threatsPath := flag.String("threats", ".github/threat-catalog.yaml", "threat catalog")
	capsPath := flag.String("capabilities", ".github/capability-catalog.yaml", "capability catalog")
	outPath := flag.String("output", "docs/src/security_self_assessment.md", "output Markdown file")
	flag.Parse()

	threats, err := load(*threatsPath)
	check(err)
	caps, err := load(*capsPath)
	check(err)

	out := render(threats, caps, *threatsPath, *capsPath)
	check(os.WriteFile(*outPath, []byte(out), 0o600)) // #nosec G306
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

type renderer struct {
	b        strings.Builder
	th, cp   *catalog
	capTitle map[string]string
	cccThreat,
	cccCap map[string]string
	mitigates map[string][]string

	threatsURL, capsURL string
}

const repoBlobURL = "https://github.com/cloudnative-pg/cloudnative-pg/blob/main/"

func sourceURL(path string) string {
	return repoBlobURL + filepath.ToSlash(filepath.Clean(path))
}

func (r *renderer) w(f string, a ...any) { fmt.Fprintf(&r.b, f, a...) }

func render(th, cp *catalog, threatsPath, capsPath string) string {
	r := &renderer{
		th: th, cp: cp,
		threatsURL: sourceURL(threatsPath),
		capsURL:    sourceURL(capsPath),
		capTitle:   map[string]string{},
		cccThreat:  importTitles(th),
		cccCap:     importTitles(cp),
		mitigates:  map[string][]string{},
	}
	for _, c := range cp.Capabilities {
		r.capTitle[c.ID] = c.Title
	}
	// capability -> threats reverse index (native and CCC capability IDs)
	for _, t := range th.Threats {
		for _, m := range t.Capabilities {
			for _, e := range m.Entries {
				r.mitigates[e.ReferenceID] = append(r.mitigates[e.ReferenceID], t.ID)
			}
		}
	}

	r.header()
	r.threats()
	r.capabilities()
	return strings.TrimRight(r.b.String(), "\n") + "\n"
}

func (r *renderer) header() {
	th, cp := r.th, r.cp
	r.w("---\nid: security_self_assessment\nsidebar_position: 575\ntitle: Security self-assessment\n---\n\n")
	r.w("# Security self-assessment\n<!-- SPDX-License-Identifier: CC-BY-4.0 -->\n\n")
	r.w("<!-- This page is generated by hack/gemara-docs from .github/threat-catalog.yaml\n")
	r.w("     and .github/capability-catalog.yaml. Do not edit it by hand. -->\n\n")
	r.w("This page is the human-readable rendering of the CloudNativePG security\n")
	r.w("self-assessment, which follows the [Gemara](https://gemara.openssf.org/) model\n")
	r.w("(version %s). The authoritative sources are two machine-readable catalogs:\n\n", th.Metadata.GemaraVer)
	r.w("- the [threat catalog](%s) `%s` (version `%s`)\n", r.threatsURL, th.Metadata.ID, th.Metadata.Version)
	r.w("- the [capability catalog](%s) `%s` (version `%s`)\n\n", r.capsURL, cp.Metadata.ID, cp.Metadata.Version)
	for _, m := range th.Metadata.Mappings {
		if m.URL != "" {
			r.w("Items identified as `%s.*` come from [%s](%s) %s.\n\n", m.ID, m.Title, m.URL, m.Version)
		}
	}
	r.w("For each item, the catalogs state what CloudNativePG does and what remains\n")
	r.w("the responsibility of the user.\n\n")
	r.w(":::important[About this self-assessment]\n")
	r.w("This page is created by the CloudNativePG maintainers to perform an internal\n")
	r.w("analysis of the project's security.\n")
	r.w("It is our best-effort, critical analysis of the operator, not a security\n")
	r.w("audit, and it is not an independent assessment or attestation of the\n")
	r.w("security of CloudNativePG. It does not guarantee that the operator is free\n")
	r.w("of vulnerabilities, and it may be incomplete or lag behind the code.\n\n")
	r.w("It does not replace the risk assessment that you must perform on your own\n")
	r.w("environment, including the responsibilities that the catalogs assign to you.\n\n")
	r.w("If you find an inaccuracy, please open an issue. To report a vulnerability,\n")
	r.w("follow the [vulnerability reporting](security.md#vulnerability-reporting)\n")
	r.w("instructions instead.\n")
	r.w(":::\n\n")
}

func (r *renderer) threats() {
	th := r.th
	r.w("## Threats\n\n")
	r.w("| ID | Threat | Category |\n|---|---|---|\n")
	for _, t := range th.Threats {
		r.w("| [%s](#%s) | %s | %s |\n", t.ID, anchor(t.ID), inline(t.Title), groupTitle(th, t.Group))
	}
	r.w("\n")
	for _, g := range th.Groups {
		r.w("### %s\n\n%s\n\n", g.Title, paragraphs(g.Description))
		for _, t := range th.Threats {
			if t.Group == g.ID {
				r.threat(t)
			}
		}
	}
	r.w("### Threats defined by Common Cloud Controls\n\n")
	r.w("The following threats are defined by CCC Core. The text describes how they\n")
	r.w("apply to CloudNativePG.\n\n")
	r.imported(th, nil)
}

func (r *renderer) threat(t item) {
	r.w("#### %s: %s {#%s}\n\n%s\n\n", t.ID, inline(t.Title), anchor(t.ID), paragraphs(t.Description))
	var refs []string
	for _, m := range t.Capabilities {
		for _, e := range m.Entries {
			refs = append(refs, capLink(e.ReferenceID, r.capTitle, r.cccCap))
		}
	}
	if len(refs) > 0 {
		r.w("**Related capabilities:** %s\n\n", strings.Join(refs, ", "))
	}
}

func (r *renderer) capabilities() {
	cp := r.cp
	r.w("## Capabilities\n\n")
	r.w("| ID | Capability | Category |\n|---|---|---|\n")
	for _, c := range cp.Capabilities {
		r.w("| [%s](#%s) | %s | %s |\n", c.ID, anchor(c.ID), inline(c.Title), groupTitle(cp, c.Group))
	}
	r.w("\n")
	for _, g := range cp.Groups {
		r.w("### %s\n\n%s\n\n", g.Title, paragraphs(g.Description))
		for _, c := range cp.Capabilities {
			if c.Group != g.ID {
				continue
			}
			r.w("#### %s: %s {#%s}\n\n%s\n\n", c.ID, inline(c.Title), anchor(c.ID), paragraphs(c.Description))
			r.relatedThreats(c.ID)
		}
	}
	r.w("### Capabilities defined by Common Cloud Controls\n\n")
	r.imported(cp, r.relatedThreats)
}

// imported renders the entries a catalog imports from CCC; after, if set,
// is called with each entry ID once its text has been written.
func (r *renderer) imported(c *catalog, after func(id string)) {
	for _, imp := range c.Imports {
		for _, e := range imp.Entries {
			title, body := splitRemarks(e.Remarks)
			r.w("#### %s: %s {#%s}\n\n", e.ReferenceID, inline(title), anchor(e.ReferenceID))
			if body != "" {
				r.w("%s\n\n", paragraphs(body))
			}
			if after != nil {
				after(e.ReferenceID)
			}
		}
	}
}

func (r *renderer) relatedThreats(id string) {
	ids := r.mitigates[id]
	if len(ids) == 0 {
		return
	}
	title := map[string]string{}
	for _, t := range r.th.Threats {
		title[t.ID] = t.Title
	}
	var refs []string
	for _, tid := range ids {
		refs = append(refs, fmt.Sprintf("[%s](#%s) (%s)", tid, anchor(tid), inline(title[tid])))
	}
	r.w("**Related threats:** %s\n\n", strings.Join(refs, ", "))
}

func capLink(id string, native, ccc map[string]string) string {
	t := native[id]
	if t == "" {
		t = ccc[id]
	}
	if t == "" {
		return fmt.Sprintf("[%s](#%s)", id, anchor(id))
	}
	return fmt.Sprintf("[%s](#%s) (%s)", id, anchor(id), inline(t))
}
