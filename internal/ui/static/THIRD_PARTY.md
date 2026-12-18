# Third-party assets

Vendored into `internal/ui/static/` and embedded in the binary. Nothing is
fetched at runtime and no CDN is involved, so the UI works with no network
access of its own and a serving host needs no package manager.

| Asset | Version | Licence | Upstream |
| --- | --- | --- | --- |
| `htmx.min.js` | 2.0.10 | 0BSD | https://github.com/bigskysoftware/htmx |
| `LICENSE.htmx` | — | 0BSD (licence text) | https://unpkg.com/htmx.org@2.0.10/LICENSE |
| `mdi-upload`, `mdi-download`, modified (inline in `templates/partials/transcriptList.html`, templates `icon-sent` / `icon-received`) | master, fetched 2026-12-18 | Pictogrammers Free License — icons Apache 2.0 | https://github.com/Templarian/MaterialDesign |

The two Material Design Icons are the transcript list's direction markers
(sent user text / received reply). They are based on the shapes Nerd Fonts
ships as `nf-md-upload` (U+F0552) and `nf-md-download` (U+F01DA), drawn as
inline SVG so the page needs no icon font. **Modified:** the base bar keeps
upstream's path, but the solid block arrow is replaced by a thin stroked
shaft with an open head, which stays legible at row-text sizes. Upstream's
licence puts the icons under Apache 2.0
(https://github.com/Templarian/MaterialDesign/blob/master/LICENSE).

htmx is used for in-page interactions only (filter swaps, lazy fragment loads,
the reload toast); navigation is ordinary links. Note the licence is **0BSD**,
not BSD-2-Clause: the zero-clause variant drops the attribution requirement
entirely, which is why there is no separate attribution obligation here — the
licence file is included because the source distribution ships it, not because
it is required.

Files were fetched once, at implementation time, from the versions named above.
Everything else under `internal/ui/static/` is ours, not vendored — `app.css`
and the small per-page scripts (`discovery.js`, `laneTimeline.js`, …) — apart
from the two icon paths above, which live in a template rather than here.

uPlot was vendored here until #54: the old Overview was a pivot table with a
uPlot time-series chart, and the newui rebuild replaced that page with a
server-rendered SVG sankey. The chart, its data endpoint and the library were
deleted together — the current Overview computes its geometry in Go, so the UI
now carries no charting dependency at all.
