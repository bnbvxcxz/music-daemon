#!/usr/bin/env bash
set -euo pipefail

python3 - <<'PY'
import glob
import os
import re
import sys

errors = []

# 1. File/package paths referenced in AGENTS.md and STYLEGUIDE.md exist on disk.
path_re = re.compile(r'`((?:cmd|internal|scripts|dev)/[A-Za-z0-9_./-]+/?)`')
for doc in ("AGENTS.md", "STYLEGUIDE.md"):
    if not os.path.exists(doc):
        errors.append(f"missing doc: {doc}")
        continue
    with open(doc, "r", encoding="utf-8") as f:
        text = f.read()
    for m in path_re.finditer(text):
        p = m.group(1)
        if "*" in p:
            continue
        if not os.path.exists(p.rstrip("/")):
            errors.append(f"{doc}: referenced path does not exist: {p}")

# 2. Every partial/template file in internal/web/templates/ is referenced in internal/web/.
web_go_sources = ""
for gof in glob.glob("internal/web/*.go"):
    with open(gof, "r", encoding="utf-8") as f:
        web_go_sources += f.read() + "\n"

for tf in sorted(glob.glob("internal/web/templates/*.html")):
    base = os.path.basename(tf)
    if base not in web_go_sources:
        errors.append(f"unreferenced template: {tf}")

# 3. Every href, hx-get, and hx-post literal path in internal/web/templates/*.html
#    matches a registered route pattern in internal/web/.
route_re = re.compile(r'mux\.HandleFunc\(\s*"(?:[A-Z]+\s+)?(/[^"]+)"')
routes = set()
for gof in glob.glob("internal/web/*.go"):
    with open(gof, "r", encoding="utf-8") as f:
        for m in route_re.finditer(f.read()):
            routes.add(m.group(1))

# Convert Go ServeMux patterns (with {param}) to compiled regexes.
route_patterns = []
for r in sorted(routes):
    if r == "/{$}":
        r = "/"
    pat = "^" + re.sub(r'\{[^}]+\}', r'[^/]+', re.escape(r).replace(r'\{', '{').replace(r'\}', '}')) + "$"
    route_patterns.append(re.compile(pat))

def route_matches(path: str) -> bool:
    return any(p.match(path) for p in route_patterns)

attr_re = re.compile(r'\b(?:href|hx-get|hx-post)="([^"]*)"')
for tf in sorted(glob.glob("internal/web/templates/*.html")):
    with open(tf, "r", encoding="utf-8") as f:
        html = f.read()
    for m in attr_re.finditer(html):
        raw = m.group(1).strip()
        if not raw or raw.startswith("#") or raw.startswith("http://") or raw.startswith("https://") or raw.startswith("mailto:"):
            continue
        if not raw.startswith("/"):
            continue
        if "{{" in raw:
            continue
        clean = raw.split("#", 1)[0].split("?", 1)[0]
        if not route_matches(clean):
            errors.append(f"{tf}: unmatched route {raw!r}")

if errors:
    for e in errors:
        print(e, file=sys.stderr)
    sys.exit(1)

print("drift_check.sh: OK")
PY
