#!/bin/sh
# Clone the sibling repositories at the commits recorded in repos.json.
# usage: fetch-repos.sh [target-dir]   (default: ../siblings next to framework/)
set -eu
here=$(cd "$(dirname "$0")/.." && pwd)
dest=${1:-"$here/../siblings"}
mkdir -p "$dest"
python3 - "$here/repos.json" <<'PY' | while read -r repo commit; do
import json, sys
for r in json.load(open(sys.argv[1]))["repos"]:
    print(r["repo"], r["commit"])
PY
    dir="$dest/${repo#*/}"
    if [ ! -d "$dir/.git" ]; then
        git init -q "$dir"
        git -C "$dir" remote add origin "https://github.com/$repo"
    fi
    git -C "$dir" fetch -q --depth 1 origin "$commit"
    git -C "$dir" checkout -q --detach FETCH_HEAD
    echo "$repo at $commit"
done
