# openfmr.org

Static pages, and nothing loaded from other companies. `site.js` adds movement and the buttons to copy commands. Every page must also work without it, and nothing may move for people who ask their computer for less motion.

- `index.html` is the home page.
- The pages under `/guide/` are made from [docs/guide](../docs/guide) and [api/samples.json](../api/samples.json), so each guide is written only once.
- The pages under `/design/` are made from [docs/design](../docs/design) in the same way.

`build/main.go` has the order of both. Add a new page there; the build stops if one is missing.

To see it all:

```sh
cd website/build
go run . /tmp/openfmr-site
cd /tmp/openfmr-site && python3 -m http.server 8000
```

This also checks every link. To publish what is on `main`: `website/publish.sh`. The host can keep showing old pages for a minute or so. After changing `style.css` or `site.js`, raise the number after `?v=` in `index.html` and `build/page.html`, so that browsers load the new one.

Keep the claims true: when a feature is finished, update `index.html` and `docs/guide/scope.md`. The typeface is Figtree, under the licence in `fonts/OFL.txt`.
