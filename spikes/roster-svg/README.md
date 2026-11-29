# roster-svg spike (#1881)

Mockups for a tree-shaped crew roster drawn as plain SVG with standard SMIL
animation. It does not touch `crew roster-render`; it is a standalone Go module
(stdlib only) that reads a roster snapshot and writes SVG.

Colours come from `crew/internal/rosterrender/palette.go` (catppuccin mocha);
each worker's dot and name use its codename colour from the fixture.

## Directions

All three show the same data: dispatcher, workers (state border, codename,
issue, title, tier · engine · model, CI badge, review round, remote-host tag),
role panes, stacked PRs, held and queued tasks, state legend and budget strip.

| direction | layout                                                                           | rationale                                                                                                                      |
| --------- | -------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ |
| `tree`    | top-down; dispatcher root, orthogonal bus per row of workers, roles hang beneath | The closest to the original D2 card tree. Parentage reads at a glance; role panes sit visibly under the worker that owns them. |
| `lanes`   | left-to-right; one lane per worker, roles inline to the right                    | Reads like a table: every worker is a full-width row with room for the title and status line. Best for few workers.            |
| `repos`   | top-down; dispatcher → one group box per repo → compact cards in 4 columns       | The only direction that names the repo. Queued and held tasks get their own dashed group.                                      |

Edges: a green dotted overlay flows toward working workers, a blue arrow with a
"stacked PR" label joins a stacked child to its base, dashed edges lead to
held and queued tasks, a failed worker's edge is dim red.

## Motion

SMIL only (`<animate>`), on `stroke-dashoffset`, `opacity` and `stroke-width`;
the test also permits `stroke`, `fill` and `transform` (colour = stroke/fill).
No filters, scripts, `foreignObject`, CSS `@keyframes` or `aeye-*` classes.

- working: flowing dots on the edge into the worker
- blocked: slow `stroke-width` pulse on the border (waiting on the dispatcher)
- changed in the last minute (`changed_ago_s < 60`): a glow ring, drawn as a
  stroked rounded rect whose `opacity` pulses (resvg has no filters)
- everything else is still

The static first frame is complete without any animation: dashes are static
`stroke-dasharray`, and the glow ring has a visible base opacity.

## Scaling, 3 → 20 workers

Canvas width is fixed at 1600 and height grows with the layout (viewBox):

| fixture                | tree | lanes | repos |
| ---------------------- | ---- | ----- | ----- |
| a: 3 workers           | 446  | 314   | 440   |
| b: 10 workers          | 756  | 1008  | 738   |
| c: 20 workers, 2 repos | 1094 | 1470  | 932   |

- `lanes` is linear (one row per worker) and is the weakest at scale; half the
  width stays empty. Good up to about 8 workers.
- `tree` wraps rows at 6 columns, so height grows by one row per 6 workers.
  It does not show the repo, so a crew spanning repos loses that context.
- `repos` packs 4 compact cards per row inside each repo box and scales best,
  at the cost of more truncated titles (cards are 212 px wide).

## Readability at an aeye pane

Assumed pane: about 1600 × 1000 px. At that size `tree-b` and `repos-b` fit
whole; `lanes-b` just fits (1008 px). Body text is 11-13 px at 1600 wide, so
titles and status lines are legible but small; a pane under about 1100 px wide
would need the card text enlarged or the column count reduced. Fixture c in
any direction exceeds 1000 px tall and needs scaling or scrolling.

## Previews (fixture b, rendered with resvg)

`tree`:

![tree](out/tree-b.png)

`lanes`:

![lanes](out/lanes-b.png)

`repos`:

![repos](out/repos-b.png)

## Run

```fish
cd spikes/roster-svg
go run . -fixtures          # rewrite fixtures/*.json, then run prettier on them
go run . -all               # 3 directions x 3 fixtures -> out/<dir>-<fixture>.svg
go run . -in fixtures/b.json -dir tree -out /tmp/tree-b.svg
go vet ./... ; go test ./...
```

Validate and render (what `main_test.go` runs; any nonzero exit or stderr
output is a failure; `resvg` via `nix shell nixpkgs#resvg` if it is not on PATH):

```fish
resvg --skip-system-fonts --use-fonts-dir $AEYE_D2_FONT_DIR \
  --font-family 'Source Sans 3' --serif-family 'Source Sans 3' \
  --sans-serif-family 'Source Sans 3' out/tree-b.svg out/tree-b.png
```

To see the motion, open any `out/*.svg` in a browser (`firefox out/tree-b.svg`).
resvg and aeye show only the first frame until aeye's SMIL support lands.

## Recommendation

Ship `tree` as the default, folding in `repos` grouping when the crew spans
more than one repo (or past about 12 workers). `tree` keeps the original shape
the owner wanted and shows roles under their worker; `repos` is the same tree
with a repo level and scales best. Drop `lanes`: it is the most readable for 3
workers but grows linearly and wastes half the canvas.

## Known limits

- `repos` runs off the 1600 px canvas with five or more repo groups (each group is at least 252 px wide); a real renderer must wrap groups onto a second band.
- Fixtures use two repos at most, so this is not visible in the previews.
