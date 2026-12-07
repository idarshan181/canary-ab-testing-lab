.PHONY: up down test dev scan hooks

up:
	docker compose up -d --wait

down:
	docker compose down -v

test:
	! grep -n '5432:' compose.yaml  # host port 5432 stays free
	cd server && go test ./...

dev:
	cd server && go run .

scan:
	gitleaks detect --no-banner --redact

hooks:
	git config core.hooksPath .githooks
