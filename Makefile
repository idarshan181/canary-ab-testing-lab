.PHONY: up down test test-int dev logs scan hooks

up:
	docker compose up -d --build --wait

down:
	docker compose down -v

test:
	! grep -n '5432:' compose.yaml  # host port 5432 stays free
	cd server && go test ./...

# Real Postgres through testcontainers (needs Docker).
test-int:
	cd server && go test -tags integration -count=1 ./...

# Everything runs in Docker; attached logs.
dev:
	docker compose up --build

logs:
	docker compose logs -f router

scan:
	gitleaks detect --no-banner --redact

hooks:
	git config core.hooksPath .githooks
