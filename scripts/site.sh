#!/bin/sh
# SPDX-FileCopyrightText: 2026 Casey Reeves <contact@xogium.me>
# SPDX-License-Identifier: MIT

# Prepares the sources of the documentation site for Jekyll: the files of
# site/ and the pages of docs/, so that docs/ itself holds nothing that
# only the site needs. Each page gets the front matter Jekyll asks for,
# with its first heading as its title, and a table of contents; its text
# is kept from Jekyll's template language, which some examples resemble.
# docs/README.md becomes the front page.
# Usage: scripts/site.sh <directory>, which must not exist yet.
set -eu

if [ $# -ne 1 ]; then
	echo "Usage: scripts/site.sh <directory>" >&2
	exit 2
fi
out=$1
cd "$(dirname "$0")/.."
if [ -e "$out" ]; then
	echo "$out exists already; give a directory that does not." >&2
	exit 1
fi
mkdir -p "$out"
cp -R site/. docs/examples "$out/"

for page in docs/*.md; do
	name=$(basename "$page")
	target=$name
	if [ "$name" = README.md ]; then
		target=index.md
	fi
	title=$(sed -n 's/^# //p' "$page" | head -n 1)
	if [ -z "$title" ]; then
		echo "$page has no first-level heading to take its title from." >&2
		exit 1
	fi
	{
		printf -- '---\nlayout: default\ntitle: "%s"\nsource_name: %s\n---\n{%% raw %%}\n' "$title" "$name"
		awk -v index_page="$target" '
			/^```/ { code = !code }
			{ if (!code) gsub(/\]\(README\.md/, "](index.md") }
			!code && !contents && index_page != "index.md" && /^## / {
				print "<details markdown=\"1\">\n<summary>On this page</summary>\n\n- contents\n{:toc}\n\n</details>\n"
				contents = 1
			}
			{ print }
		' "$page"
		printf '{%% endraw %%}\n'
	} >"$out/$target"
done
