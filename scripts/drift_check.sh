#!/usr/bin/env bash
set -euo pipefail

python3 - <<'PY'
import glob
import os
import re
import sys

errors = []

# 1. File/package paths referenced in AGENTS.md, STYLEGUIDE.md, and ARCHITECTURE.md exist on disk.
path_re = re.compile(r'`((?:cmd|internal|scripts|dev)/[A-Za-z0-9_./-]+/?)`')
for doc in ("AGENTS.md", "STYLEGUIDE.md", "ARCHITECTURE.md"):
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

# 3. Every href, hx-get, hx-post, hx-delete, hx-put, hx-patch, and form action literal path
#    in internal/web/templates/*.html matches a registered route pattern in internal/web/.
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

attr_re = re.compile(r'\b(?:href|hx-get|hx-post|hx-delete|hx-put|hx-patch|action)="([^"]*)"')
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

    # 4. Every hx-select="unset" container must also specify hx-disinherit="hx-select hx-target hx-swap".
    for line_no, line in enumerate(html.splitlines(), 1):
        if 'hx-select="unset"' in line and 'hx-disinherit="hx-select hx-target hx-swap"' not in line:
            errors.append(f"{tf}:{line_no}: hx-select=\"unset\" missing hx-disinherit=\"hx-select hx-target hx-swap\"")

    # 5. Flag inline onclick/onsubmit handlers in templates.
    for line_no, line in enumerate(html.splitlines(), 1):
        if re.search(r'\bon(?:click|submit)=', line):
            errors.append(f"{tf}:{line_no}: inline onclick/onsubmit handler")

# 5b. Every hx-target="#id" and hx-select="#id" selector in templates must match an id="id" in templates.
all_template_ids = set()
all_template_html = {}
for tf in sorted(glob.glob("internal/web/templates/*.html")):
    with open(tf, "r", encoding="utf-8") as f:
        content = f.read()
    all_template_html[tf] = content
    for m in re.finditer(r'\bid="([^"{]+)"', content):
        all_template_ids.add(m.group(1))

for tf, content in all_template_html.items():
    for m in re.finditer(r'\b(?:hx-target|hx-select)="#([^"{]+)"', content):
        tid = m.group(1)
        if tid not in all_template_ids:
            errors.append(f"{tf}: selector #{tid} has no matching id={tid!r} in templates")

# 6. AGENTS.md architectural boundary invariants (non-test Go files).
for gof in sorted(glob.glob("internal/**/*.go", recursive=True)):
    if gof.endswith("_test.go"):
        continue
    with open(gof, "r", encoding="utf-8") as f:
        src = f.read()
    if gof.startswith("internal/domain/"):
        for forbidden in ('"database/sql"', '"net/http"', '"os"'):
            if forbidden in src:
                errors.append(f"{gof}: internal/domain must not import {forbidden}")
    if any(gof.startswith(p) for p in ("internal/app/", "internal/web/", "internal/worker/", "internal/scanner/", "internal/lyrics/")):
        if '"database/sql"' in src:
            errors.append(f"{gof}: must not import database/sql outside internal/store/")
    if not gof.startswith("internal/httpclient/"):
        if re.search(r'\bhttp\.(?:Client\{|Get\(|Post\(|DefaultClient\b)', src):
            errors.append(f"{gof}: raw http.Client/Get/Post/DefaultClient outside internal/httpclient/")
    if re.search(r'\bos\.(?:Getenv|LookupEnv)\(', src):
        errors.append(f"{gof}: os.Getenv/LookupEnv must live in cmd/music-daemon/")

if errors:
    for e in errors:
        print(e, file=sys.stderr)
    sys.exit(1)

print("drift_check.sh: OK")
PY
