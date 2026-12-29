// Command build makes openfmr.org: the files in website, and a page for every guide in docs/guide.
// It is a module of its own, so that the engine does not depend on what it needs.
//
// Usage, from the folder website/build: go run . <empty folder for the result>
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	"github.com/yuin/goldmark/parser"
	"github.com/yuin/goldmark/text"
)

const (
	root   = "../.." // of the repo
	github = "https://github.com/openfmr/openfmr/blob/main/"
)

// The guides, in the order in which to read them.
var groups = []struct {
	Name  string
	Pages []*page
}{
	{"Begin", []*page{
		{Name: "start", About: "Start a server and save your first patient, in ten minutes."},
		{Name: "records", About: "The parts of a health record, for people who are new to FHIR."},
		{Name: "visit", About: "A complete example: register, examine, diagnose, prescribe, and read it all back."},
	}},
	{"Build your app", []*page{
		{Name: "search", About: "Find records by name, date, code, value, or what they are linked to."},
		{Name: "changes", About: "Don't overwrite other people's changes, and know what each error means."},
		{Name: "transactions", About: "Save a whole visit at once, or load a screen with one request."},
		{Name: "bulk", About: "Move records from and to other systems, as files."},
		{Name: "notify", About: "Get a message when a record changes, instead of asking again and again."},
		{Name: "validation", About: "What is checked before a record is saved, and how to check without saving."},
		{Name: "samples", About: "One example of each kind of request, with its answer."},
	}},
	{"Protect it", []*page{
		{Name: "login", About: "Connect your login server, and choose what each token allows."},
		{Name: "access", About: "Limit people and apps to certain patients."},
	}},
	{"Run it", []*page{
		{Name: "server", About: "Install, update and look after OpenFMR."},
		{Name: "manage", About: "Add organisations, connect logins and choose who sees what, from a program."},
		{Name: "backup", About: "Back up everything, move or restore one organisation, and choose how long to keep the audit."},
		{Name: "packages", About: "Load the profiles and code lists of your country."},
		{Name: "terminology", About: "Check codes from SNOMED CT, LOINC or ICD."},
		{Name: "scope", About: "What works, what we are building, and what we leave to others."},
	}},
}

type page struct {
	Name, Title, About string
	Body               template.HTML
	Sections           []section
	Groups             any
	Previous, Next     *page
}

type section struct{ ID, Title string }

var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM), goldmark.WithParserOptions(parser.WithAutoHeadingID()))

func main() {
	log.SetFlags(0)
	if len(os.Args) != 2 {
		log.Fatal("usage: go run . <folder for the result>")
	}
	if err := build(os.Args[1]); err != nil {
		log.Fatal(err)
	}
}

func build(out string) error {
	if files, err := os.ReadDir(out); err == nil && len(files) > 0 {
		return fmt.Errorf("%s is not empty", out)
	}
	for _, name := range []string{"index.html", "style.css", "logo.svg", "robots.txt", "share.png", "fonts/figtree.woff2", "fonts/OFL.txt"} {
		b, err := os.ReadFile(filepath.Join(root, "website", name))
		if err != nil {
			return err
		}
		if err := save(filepath.Join(out, name), b); err != nil {
			return err
		}
	}
	layout, err := template.ParseFiles("page.html")
	if err != nil {
		return err
	}
	var all []*page
	for _, g := range groups {
		all = append(all, g.Pages...)
	}
	for i, p := range all {
		var source []byte
		if p.Name == "samples" {
			source, err = samples()
		} else {
			source, err = os.ReadFile(filepath.Join(root, "docs/guide", p.Name+".md"))
		}
		if err != nil {
			return err
		}
		if err := p.render(source); err != nil {
			return fmt.Errorf("%s: %w", p.Name, err)
		}
		p.Groups = groups
		if i > 0 {
			p.Previous = all[i-1]
		}
		if i+1 < len(all) {
			p.Next = all[i+1]
		}
	}
	urls := []string{"https://openfmr.org/", "https://openfmr.org/guide/"}
	for _, p := range all {
		var b bytes.Buffer
		if err := layout.ExecuteTemplate(&b, "page.html", p); err != nil {
			return err
		}
		if err := save(filepath.Join(out, "guide", p.Name, "index.html"), b.Bytes()); err != nil {
			return err
		}
		urls = append(urls, "https://openfmr.org/guide/"+p.Name+"/")
	}
	overview := &page{Title: "Guides", About: "How to try OpenFMR, build an app on it, protect it and run it.", Groups: groups}
	var b bytes.Buffer
	if err := layout.ExecuteTemplate(&b, "page.html", overview); err != nil {
		return err
	}
	if err := save(filepath.Join(out, "guide/index.html"), b.Bytes()); err != nil {
		return err
	}
	b.Reset()
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">` + "\n")
	for _, u := range urls {
		b.WriteString("<url><loc>" + u + "</loc></url>\n")
	}
	b.WriteString("</urlset>\n")
	if err := save(filepath.Join(out, "sitemap.xml"), b.Bytes()); err != nil {
		return err
	}
	return checkLinks(out)
}

func save(file string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return err
	}
	return os.WriteFile(file, b, 0o644)
}

// render fills in the page from Markdown. The first heading is its title.
func (p *page) render(source []byte) error {
	doc := markdown.Parser().Parse(text.NewReader(source))
	first, ok := doc.FirstChild().(*ast.Heading)
	if !ok || first.Level != 1 {
		return fmt.Errorf("the first line must be the title")
	}
	p.Title = words(first, source)
	doc.RemoveChild(doc, first)
	err := ast.Walk(doc, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		switch n := n.(type) {
		case *ast.Heading:
			if id, ok := n.AttributeString("id"); ok && n.Level == 2 {
				p.Sections = append(p.Sections, section{string(id.([]byte)), words(n, source)})
			}
		case *ast.Link:
			n.Destination = []byte(address(string(n.Destination)))
		}
		return ast.WalkContinue, nil
	})
	if err != nil {
		return err
	}
	var b bytes.Buffer
	if err := markdown.Renderer().Render(&b, source, doc); err != nil {
		return err
	}
	html := strings.ReplaceAll(b.String(), "<table>", `<div class="table" tabindex="0"><table>`)
	html = strings.ReplaceAll(html, "</table>", "</table></div>")
	html = strings.ReplaceAll(html, "<pre>", `<pre tabindex="0">`)
	html = strings.ReplaceAll(html, "<thead>\n<tr>\n<th></th>\n<th></th>\n</tr>\n</thead>\n", "")
	p.Body = template.HTML(html) // from our own repo
	return nil
}

func words(n ast.Node, source []byte) string {
	var b strings.Builder
	_ = ast.Walk(n, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if t, ok := n.(*ast.Text); ok && entering {
			b.Write(t.Segment.Value(source))
		}
		return ast.WalkContinue, nil
	})
	return b.String()
}

// address turns a link that works in the repo into one that works on the website.
func address(link string) string {
	if strings.Contains(link, "://") || strings.HasPrefix(link, "#") {
		return link
	}
	file, anchor, found := strings.Cut(link, "#")
	if found {
		anchor = "#" + anchor
	}
	name := strings.TrimSuffix(file, ".md")
	for _, g := range groups {
		for _, p := range g.Pages {
			if p.Name == name {
				return "/guide/" + name + "/" + anchor
			}
		}
	}
	return github + path.Join("docs/guide", file) + anchor
}

// samples makes a page from api/samples.json, which is tested against the server.
func samples() ([]byte, error) {
	b, err := os.ReadFile(filepath.Join(root, "api/samples.json"))
	if err != nil {
		return nil, err
	}
	var list []struct {
		About   string
		Planned bool
		Request struct {
			Method, Path string
			Headers      map[string]string
			Body         json.RawMessage
		}
		Answer struct {
			Status  int
			Headers map[string]string
			Body    json.RawMessage
		}
	}
	if err := json.Unmarshal(b, &list); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	out.WriteString("# Requests and answers\n\nOne example of each kind of request. Addresses follow the FHIR address of your organisation, such as `http://127.0.0.1:8080/demo/fhir/`, and every request needs a [token](login.md). An answer can hold more than is shown here.\n\nEvery change to OpenFMR is tested against these examples. Programs can read them as [one file](https://github.com/openfmr/openfmr/blob/main/api/samples.json).\n")
	show := func(headers map[string]string, body json.RawMessage) error {
		for name, value := range headers {
			fmt.Fprintf(&out, "%s: %s\n", name, value)
		}
		if len(body) > 0 {
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, body, "", "  "); err != nil {
				return err
			}
			out.WriteString("\n" + pretty.String() + "\n")
		}
		out.WriteString("```\n")
		return nil
	}
	for _, s := range list {
		if s.Planned {
			continue
		}
		fmt.Fprintf(&out, "\n## %s\n\n```http\n%s %s\n", s.About, s.Request.Method, s.Request.Path)
		if err := show(s.Request.Headers, s.Request.Body); err != nil {
			return nil, err
		}
		fmt.Fprintf(&out, "\nThe answer:\n\n```http\n%d\n", s.Answer.Status)
		if err := show(s.Answer.Headers, s.Answer.Body); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

var (
	links = regexp.MustCompile(`href="([^"]+)"`)
	ids   = regexp.MustCompile(`id="([^"]+)"`)
)

// checkLinks makes sure that every link inside the website leads somewhere, and that every link
// to a file in the repo names one that exists.
func checkLinks(out string) error {
	return filepath.WalkDir(out, func(file string, d fs.DirEntry, err error) error {
		if err != nil || filepath.Ext(file) != ".html" {
			return err
		}
		b, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		for _, m := range links.FindAllStringSubmatch(string(b), -1) {
			link, anchor, _ := strings.Cut(m[1], "#")
			target := file
			for _, prefix := range []string{github, strings.Replace(github, "/blob/", "/tree/", 1)} {
				if rest, ok := strings.CutPrefix(link, prefix); ok {
					if _, err := os.Stat(filepath.Join(root, rest)); err != nil {
						return fmt.Errorf("%s: broken link %s", file, m[1])
					}
				}
			}
			switch {
			case strings.Contains(link, "://"):
				continue
			case strings.HasPrefix(link, "/"):
				target = filepath.Join(out, link)
			case link != "":
				target = filepath.Join(filepath.Dir(file), link)
			}
			target, _, _ = strings.Cut(target, "?")
			if info, err := os.Stat(target); err == nil && info.IsDir() {
				target = filepath.Join(target, "index.html")
			}
			content, err := os.ReadFile(target)
			if err != nil {
				return fmt.Errorf("%s: broken link %s", file, m[1])
			}
			if anchor == "" {
				continue
			}
			found := false
			for _, id := range ids.FindAllStringSubmatch(string(content), -1) {
				found = found || id[1] == anchor
			}
			if !found {
				return fmt.Errorf("%s: nothing at %s", file, m[1])
			}
		}
		return nil
	})
}
