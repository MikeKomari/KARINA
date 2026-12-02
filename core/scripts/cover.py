"""Merge a Go -coverpkg profile and print per-package statement coverage."""
import collections
import sys

seen = {}
for line in open(sys.argv[1]).read().splitlines()[1:]:
    loc, n, c = line.rsplit(" ", 2)
    prev = seen.get(loc, (0, 0))
    seen[loc] = (int(n), max(int(c), prev[1]))
stats = collections.defaultdict(lambda: [0, 0])
for loc, (n, c) in seen.items():
    pkg = loc.split(":")[0].rsplit("/", 1)[0].split("core/")[1]
    stats[pkg][0] += n
    stats[pkg][1] += n if c > 0 else 0
for pkg, (n, c) in sorted(stats.items()):
    print(f"{pkg:28s} {100 * c / n:5.1f}%")
