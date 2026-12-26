#!/bin/sh
# Builds the synthetic workspace for the AID film. Fictional projects only.
set -eu
W=${1:?usage: sample-projects.sh DIR}
if [ -e "$W" ] && [ ! -e "$W/.aid-film-sample" ]; then echo "refusing: $W exists and is not a sample folder" >&2; exit 1; fi
rm -rf "$W"; mkdir -p "$W"; chmod 700 "$W"; touch "$W/.aid-film-sample"
mk() { d="$W/$1"; mkdir -p "$d"; git -C "$d" init -q -b main; }
commit() { git -C "$W/$1" add -A >/dev/null; git -C "$W/$1" -c user.name=Demo -c user.email=demo@example.com commit -qm "Initial commit"; }

mk northwind-shop
cat > "$W/northwind-shop/README.md" <<'X'
# Northwind Shop

Outdoor gear, stock levels and checkout.
X
mkdir -p "$W/northwind-shop/public"
cat > "$W/northwind-shop/public/index.html" <<'X'
<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Northwind Shop</title><style>
body{margin:0;font:18px/1.5 -apple-system,system-ui,sans-serif;background:#0f2a24;color:#eef7f2;display:grid;place-items:center;min-height:100vh}
main{text-align:center}h1{font-size:64px;letter-spacing:-.04em;margin:0}p{color:#a9cfc0;font-size:24px}
.tiles{display:flex;gap:18px;justify-content:center;margin-top:30px}.tiles div{width:170px;height:120px;border-radius:16px;background:linear-gradient(135deg,#2f7d62,#1b4d3e);display:grid;place-items:center;font-weight:600}
</style></head><body><main><h1>Northwind Shop</h1><p>Gear for the long way round.</p><div class="tiles"><div>Tents</div><div>Packs</div><div>Boots</div></div></main></body></html>
X
cat > "$W/northwind-shop/.aid.yml" <<'X'
servers:
  - id: web
    label: Shop preview
    url: http://127.0.0.1:4310/
    cwd: public
    command: ["python3", "-m", "http.server", "4310", "--bind", "127.0.0.1"]
X
commit northwind-shop

mk brand-kit
cat > "$W/brand-kit/README.md" <<'X'
# Brand Kit

Logos, colours and page mockups for the design team.
X
mkdir -p "$W/brand-kit/scripts" "$W/brand-kit/skills/variants" "$W/brand-kit/bin"
echo 'print("mockup")' > "$W/brand-kit/scripts/mockup.py"
printf '# Variants\n\nProduce alternative versions of a design.\n' > "$W/brand-kit/skills/variants/SKILL.md"
printf '#!/bin/sh\necho palette\n' > "$W/brand-kit/bin/palette"; chmod +x "$W/brand-kit/bin/palette"
cat > "$W/brand-kit/TOOLS.yml" <<'X'
schema: aid-tools/1
tools:
  - id: mockup
    summary: Render a page mockup from a short brief.
    kind: script
    path: scripts
    entry: scripts/mockup.py
    interfaces:
      - {kind: command, name: python3 scripts/mockup.py --brief brief.md}
  - id: variants
    summary: Turn a page mockup into three design alternatives.
    kind: skill
    path: skills/variants
    entry: skills/variants/SKILL.md
    interfaces:
      - {kind: skill, name: variants}
  - id: palette
    summary: Print the brand colours as CSS variables.
    kind: cli
    path: bin
    entry: bin/palette
    interfaces:
      - {kind: command, name: bin/palette --css}
X
commit brand-kit

mk field-notes
printf '# Field Notes\n\nA small notebook app for trips and sketches.\n' > "$W/field-notes/README.md"
printf '.PHONY: dev\ndev:\n\tnpm run dev\n' > "$W/field-notes/Makefile"
commit field-notes

mk studio-site
printf '# Studio Site\n\nSelected work from an independent design studio.\n' > "$W/studio-site/README.md"
cat > "$W/studio-site/package.json" <<'X'
{"name":"studio-site","description":"Selected work from an independent design studio.","scripts":{"dev":"astro dev","build":"astro build"}}
X
commit studio-site

mk harbor-docs
printf '# Harbor Docs\n\nShipping schedules and port procedures.\n' > "$W/harbor-docs/README.md"
cat > "$W/harbor-docs/package.json" <<'X'
{"name":"harbor-docs","description":"Shipping schedules and port procedures.","scripts":{"start":"vitepress dev"}}
X
commit harbor-docs

mk recipe-box
printf '# Recipe Box\n\nWeekend side project: recipes with shopping lists.\n' > "$W/recipe-box/README.md"
printf '.PHONY: run\nrun:\n\tgo run ./cmd/recipes\n' > "$W/recipe-box/Makefile"
commit recipe-box

# Each product has a separate app, API and handbook. The collector reads real
# Git folders and tool entry points, just as it would in a user's workspace.
tool() {
  id="$slug-$1"
  if [ "$2" = skill ]; then
    folder="skills/$id"; entry="$folder/SKILL.md"; interface="skill, name: $id"
  else
    folder=bin; entry="bin/$id"; interface="command, name: $entry"
  fi
  mkdir -p "$d/$folder"
  echo "$3" > "$d/$entry"
  cat >> "$d/TOOLS.yml" <<YAML
  - id: $id
    summary: $3
    kind: $2
    path: $folder
    entry: $entry
    interfaces:
      - {kind: $interface}
YAML
}
project() {
  mk "$slug$1"
  printf '# %s%s\n\n%s\n' "$name" "$2" "$3" > "$d/README.md"
  printf 'schema: aid-tools/1\ntools:\n' > "$d/TOOLS.yml"
  printf '.PHONY: dev\ndev:\n\t%s\n' "$4" > "$d/Makefile"
}
while IFS='|' read -r slug name topic; do
  project '' '' "$topic." 'npm run dev'
  tool screens script "Capture $name at phone and desktop widths."
  tool review skill "Review the $name screens for accessibility."
  commit "$slug"
  project -api ' API' "Data and endpoints for $name." 'go run ./cmd/api'
  tool seed script "Load sample data for $name."
  case "$slug" in *-*)
    tool changes script "Compare two versions of the $name API."
    tool upgrade skill "Write a migration guide for $name clients."
  esac
  commit "$slug-api"
  project -docs ' Handbook' "Guides and worked examples for $name." 'vitepress dev'
  tool links script "Check links in the $name handbook."
  commit "$slug-docs"
done <<'PRODUCTS'
alpine-atlas|Alpine Atlas|Hiking maps with offline trail notes
beacon|Beacon|Uptime reports for public websites
canvas-press|Canvas Press|Editorial calendar for independent publishers
cedar|Cedar|A searchable library of wood samples
city-loop|City Loop|Bike routes and repair stations
daylight|Daylight|Sunrise alerts for photographers
drift-log|Drift Log|A sailing journal with tide charts
ember|Ember|Campground booking and check-in
ferry-watch|Ferry Watch|Live departures for island ferries
folio|Folio|Portfolio builder for illustrators
garden-club|Garden Club|Neighbourhood seed exchange
glacier|Glacier|Long-term storage for research datasets
green-room|Green Room|Rehearsal bookings for musicians
horizon|Horizon|Panorama stitching for drone photos
ink-well|Ink Well|Proofreading desk for short fiction
juniper|Juniper|Plant identification by leaf shape
kite-school|Kite School|Wind forecasts and lesson bookings
lighthouse|Lighthouse|A directory of coastal landmarks
map-room|Map Room|Historical maps with modern overlays
meadow|Meadow|Bird counts from volunteer surveys
night-sky|Night Sky|An observing calendar for stargazers
orchard|Orchard|Harvest estimates and delivery dates
paper-trail|Paper Trail|Expense reports from scanned receipts
quarry|Quarry|Full-text search for field interviews
rain-check|Rain Check|Weather alerts for outdoor events
relay|Relay|Shift handovers for support teams
signal-box|Signal Box|Timetable editor for heritage railways
sundial|Sundial|Meeting times across time zones
tape-deck|Tape Deck|Podcast editing and show notes
uplink|Uplink|Satellite pass predictions
valley-guide|Valley Guide|Local food and walking tours
vista|Vista|Print layouts for photo books
wave-lab|Wave Lab|Surf conditions from offshore buoys
willow|Willow|Community tree inventory
yard-sale|Yard Sale|Local listings for used furniture
zenith|Zenith|Climbing routes and training plans
PRODUCTS
echo "$W"
