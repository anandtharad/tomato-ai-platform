.PHONY: env up mock down test lint conformance
C := docker compose -f infra/docker-compose.yml
M := $(C) -f infra/docker-compose.mock.yml

env: ## create infra/.env with fresh secrets
	@test -f infra/.env && echo "infra/.env already exists" || \
	 (sed -e "s|^POSTGRES_PASSWORD=.*|POSTGRES_PASSWORD=$$(openssl rand -hex 24)|" \
	      -e "s|^KEY_PEPPER=.*|KEY_PEPPER=$$(openssl rand -hex 32)|" \
	      -e "s|^CONSOLE_PASSWORD=.*|CONSOLE_PASSWORD=$$(openssl rand -hex 12)|" .env.example > infra/.env && chmod 600 infra/.env && echo "wrote infra/.env")
up: ## real providers
	$(C) up -d --build --wait
mock: ## no keys needed
	$(M) up -d --build --wait
down:
	$(M) down
lint:
	cd services/gateway && golangci-lint run ./...
test: ## needs a Redis; set TEST_REDIS_URL
	cd services/gateway && go test -race ./...
conformance: ## official OpenAI SDK against BASE_URL
	python3 -m pytest -q tests/conformance
