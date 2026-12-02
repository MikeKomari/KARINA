# KARINA — demo task runner. All payments are SIMULATED.
SHELL := /bin/bash
TEST_DATABASE_URL ?= postgres://postgres@localhost:5433/karina_test?sslmode=disable

.PHONY: fixtures deploy-keys up down logs demo-reset test test-go test-agent test-web lint eval cover native-up native-down

up:            ## Build and start everything with seeded data
	docker compose up -d --build
	@echo "Console: http://localhost:3000   (all payments simulated)"

down:          ## Stop everything (keeps keys and DB volumes)
	docker compose down

logs:
	docker compose logs -f --tail=100

demo-reset:    ## Clean demo state (<10s): wipe mandates/decisions/audit, reset console and rail
	@time ( docker compose exec -T karina /karina reset-demo && \
	  curl -fsS -X POST localhost:8070/demo/reset >/dev/null && echo "demo reset" )

test: test-go test-agent test-web ## Unit + integration tests (Go needs a Postgres at TEST_DATABASE_URL)

test-go:
	cd core && KARINA_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test ./... -count=1
	# again in pooler mode (Supabase transaction pooler / PgBouncer: no server-side prepared statements)
	cd core && DB_SIMPLE_PROTOCOL=1 KARINA_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test ./... -count=1

test-agent:
	cd agent && KARINA_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" npm test

test-web:
	cd web && npm test

lint:          ## fixture copies in sync, golangci-lint, eslint, tsc --noEmit
	node scripts/sync-fixtures.mjs --check
	cd core && golangci-lint run ./...
	cd agent && npx eslint src && npx tsc --noEmit -p tsconfig.json
	cd web && npx eslint . && npx tsc --noEmit

eval:          ## Run the 41-case eval (k=5) inside the agent container and print the report table
	docker compose exec -T -e EVAL_K=$${EVAL_K:-5} agent node dist/eval/run.js

cover:         ## Go coverage per package (policy = internal/domain, audit = internal/audit)
	cd core && KARINA_TEST_DATABASE_URL="$(TEST_DATABASE_URL)" go test ./internal/... -count=1 -coverpkg=./internal/... -coverprofile=coverage.out >/dev/null && python3 scripts/cover.py coverage.out

fixtures:      ## Copy /fixtures into each deployable package (run after editing fixtures)
	node scripts/sync-fixtures.mjs

deploy-keys:   ## Generate deploy keys and the KARINA_KEYS_JSON bundle in .deploy-keys/ (git-ignored)
	cd core && KEYS_DIR=../.deploy-keys go run ./cmd/karina keygen && KEYS_DIR=../.deploy-keys go run ./cmd/karina keys-bundle > ../.deploy-keys/bundle.json
	@echo "Bundle written to .deploy-keys/bundle.json (secret: paste only into Vercel env settings)"

native-up:     ## Run the stack without Docker (needs Go, Node 22, a Postgres at DATABASE_URL)
	./scripts/native.sh up

native-down:
	./scripts/native.sh down
