// Package fixtures embeds the synthetic seed data. The files in data/ are copies of /fixtures,
// kept in sync by scripts/sync-fixtures.mjs (checked by `make lint`), so the service can seed
// itself with no filesystem access (e.g. on Vercel).
package fixtures

import _ "embed"

//go:embed data/catalog.json
var catalog []byte

//go:embed data/seed.json
var seed []byte

// Catalog returns the synthetic merchants and items (catalog.json).
func Catalog() []byte { return catalog }

// Seed returns the synthetic principals and agents (seed.json).
func Seed() []byte { return seed }
