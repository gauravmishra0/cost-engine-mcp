.PHONY: help build run test clean docker-build docker-up docker-down db-setup db-connect

# Default target
help:
	@echo "Cost Engine - Multi-cloud Pricing API"
	@echo ""
	@echo "Usage:"
	@echo "  make build          Build API binary"
	@echo "  make run            Run API locally"
	@echo "  make test           Run tests"
	@echo "  make clean          Remove binaries and logs"
	@echo ""
	@echo "Docker Commands:"
	@echo "  make docker-build   Build Docker image"
	@echo "  make docker-up      Start services with Docker Compose"
	@echo "  make docker-down    Stop Docker services"
	@echo "  make docker-logs    View Docker logs"
	@echo ""
	@echo "Database Commands:"
	@echo "  make db-setup       Initialize database schema"
	@echo "  make db-reset       Reset database (destructive!)"
	@echo "  make db-connect     Connect to database with psql"
	@echo ""

# Build API binary
build:
	@echo "Building API..."
	@mkdir -p bin
	CGO_ENABLED=0 go build -o bin/api cmd/api/main.go
	@echo "✓ API binary: bin/api"

# Run API locally (requires .env file)
run:
	@echo "Starting API on port 9090..."
	@if [ ! -f .env ]; then \
		echo "Error: .env file not found. Copy .env.example to .env first."; \
		exit 1; \
	fi
	@export $$(cat .env | xargs) && ./bin/api

# Run tests
test:
	@echo "Running tests..."
	go test -v -cover ./...
	@echo "✓ Tests complete"

# Clean build artifacts
clean:
	@echo "Cleaning build artifacts..."
	rm -rf bin/
	rm -f *.log
	rm -rf /tmp/api.log
	@echo "✓ Clean complete"

# Docker commands
docker-build:
	@echo "Building Docker image..."
	docker build -f Dockerfile.api -t gauravmishra0/cost-engine:latest .
	@echo "✓ Docker image built: gauravmishra0/cost-engine:latest"

docker-up:
	@echo "Starting services..."
	docker compose up -d
	@echo "✓ Services started"
	@echo ""
	@echo "API: http://localhost:9090"
	@echo "Health: http://localhost:9090/v1/health"
	@echo ""
	@echo "View logs: make docker-logs"

docker-down:
	@echo "Stopping services..."
	docker compose down
	@echo "✓ Services stopped"

docker-logs:
	@echo "Streaming Docker logs (Ctrl+C to exit)..."
	docker logs cost-engine-api -f

# Database commands
db-setup:
	@echo "Setting up database..."
	@if [ ! -f scripts/setup_database.sh ]; then \
		echo "Error: scripts/setup_database.sh not found"; \
		exit 1; \
	fi
	@./scripts/setup_database.sh
	@echo "✓ Database setup complete"

db-reset:
	@echo "⚠️  WARNING: This will delete all data!"
	@read -p "Are you sure? (yes/no): " confirm && [ "$$confirm" = "yes" ] || exit 1
	@./scripts/setup_database.sh --reset
	@echo "✓ Database reset complete"

db-connect:
	@echo "Connecting to database..."
	@DB_USER=$${DB_USER:-postgres}; \
	DB_NAME=$${DB_NAME:-pricing}; \
	DB_HOST=$${DB_HOST:-localhost}; \
	DB_PORT=$${DB_PORT:-5432}; \
	psql -h $$DB_HOST -p $$DB_PORT -U $$DB_USER -d $$DB_NAME

# Quick health check
health:
	@echo "Checking API health..."
	@curl -s http://localhost:9090/v1/health | jq . || echo "API not responding"

# Format code
fmt:
	@echo "Formatting code..."
	go fmt ./...
	@echo "✓ Code formatted"

# Run linter
lint:
	@echo "Running linter..."
	go vet ./...
	@echo "✓ Linting complete"
