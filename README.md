# Cost Engine

Multi-cloud pricing ingestion and cost resolution engine for AWS, Azure, and Google Cloud Platform. Exposes an HTTP API and an MCP (Model Context Protocol) server for AI-native cost queries.

## Overview

Cost Engine is a high-performance Go service that:
- **Syncs** pricing data from AWS, Azure, and GCP public pricing APIs — all regions, no hardcoding
- **Normalizes** all pricing to a unified schema (USD, standardized service categories)
- **Resolves** costs for cloud resources via REST API or MCP tool call
- **Tracks** pricing versions independently per cloud provider
- **Scales** with streaming batch processing (configurable batch size)

### Features


services), Azure (Retail Prices API), GCP (Cloud Billing API)
- ✅ **Full-region sync**: Discovers all available regions dynamically — no hardcoded lists
- ✅ **Region-optimized AWS fetch**: Uses per-region pricing endpoints (~8 MB vs ~1.5 GB global)
- ✅ **Provider-scoped versioning**: Each cloud maintains independent pricing versions
- ✅ **Streaming batch processing**: Memory-efficient ingestion with configurable batch size
- ✅ **MCP server**: AI assistants (Claude, etc.) can query costs via `resolve_cost` tool
- ✅ **Automated sync**: Optional cron scheduler for daily pricing updates
- ✅ **PostgreSQL storage**: Optimized schema with indexes for fast queries
- ✅ **Docker ready**: Single-command deployment

## Architecture

```
┌──────────────────────────────────────────────────────────────────┐
│                         Cost Engine                               │
│                                                                    │
│  ┌─────────────────────────┐    ┌──────────────────────────────┐  │
│  │     HTTP API (Gin)       │    │    MCP Server (stdio)        │  │
│  │  POST /v1/ingest/*/sync  │    │  Tool: resolve_cost          │  │
│  │  POST /v1/cost/resolve   │    │  Tool: get_health            │  │
│  │  GET  /v1/health         │    │  (JSON-RPC 2.0 over stdio)   │  │
│  │  GET  /v1/metadata/*     │    └──────────────────────────────┘  │
│  └────────────┬────────────┘                                       │
│               │                                                     │
│  ┌────────────▼────────────────────────────────────────────────┐   │
│  │                    Sync Layer                                │   │
│  │  AWS: region_index.json → per-region endpoint → stream      │   │
│  │  Azure: Retail Prices API → paginated fetch                  │   │
│  │  GCP: Cloud Billing API → SKU streaming                      │   │
│  │                                                              │   │
│  │  Region discovery priority:                                  │   │
│  │    request body → {CLOUD}_REGIONS env → provider API        │   │
│  └────────────┬────────────────────────────────────────────────┘   │
│               │                                                     │
│  ┌────────────▼────────────────────────────────────────────────┐   │
│  │                    PostgreSQL                                │   │
│  │  pricing_versions (provider-scoped, daily)                   │   │
│  │  prices (normalized, indexed by provider/region/service)     │   │
│  └──────────────────────────────────────────────────────────────┘  │
└──────────────────────────────────────────────────────────────────┘
```

## Quick Start

### Prerequisites

- **Go 1.21+** (for local development)
- **PostgreSQL 14+**
- **Docker & Docker Compose** (for containerized deployment)
- **GCP API Key** (only required for GCP sync — Cloud Billing API access)

### 1. Clone

```bash
git clone <repository-url>
cd cost-engine
```

### 2. Setup Database

```bash
# Using the setup script (recommended)
./scripts/setup_database.sh --user postgres --db pricing

# Or manually
psql -d postgres -c "CREATE DATABASE pricing;"
psql -d pricing -f migrations/002_add_provider_to_versions.sql
```

### 3. Configure Environment

```bash
# Minimum required
export DB_HOST=localhost
export DB_USER=postgres
export DB_PASSWORD=yourpassword
export DB_NAME=pricing

# Required only for GCP sync
export GCP_API_KEY=your_gcp_billing_api_key

# Optional — pin specific regions instead of auto-discovering all
export AWS_REGIONS=us-east-1,us-west-2
export AZURE_REGIONS=eastus,westeurope
export GCP_REGIONS=us-central1,europe-west1
```

### 4. Build & Run Locally

```bash
make build   # produces bin/api and bin/mcp
make run     # starts API on :9090  (requires .env file)
```

### 5. Run with Docker

```bash
docker compose up -d            # start API
docker logs cost-engine-api -f  # follow logs
docker compose down             # stop
```

## API Endpoints

### Health & Status

```
GET  /v1/health          — API health + latest pricing version info
GET  /v1/ingest/status   — per-provider sync status
```

### Pricing Sync

All sync endpoints accept an optional `regions` array. When omitted, regions are **auto-discovered** from the provider's own API.

```bash
# Sync all AWS regions (auto-discovers ~20 regions)
POST /v1/ingest/aws/sync
{}

# Sync specific AWS regions
POST /v1/ingest/aws/sync
{ "regions": ["us-east-1", "eu-west-1"] }

# Sync all Azure regions (auto-discovers ~60 regions)
POST /v1/ingest/azure/sync
{}

# Sync specific Azure regions
POST /v1/ingest/azure/sync
{ "regions": ["eastus", "westeurope"] }

# Sync all GCP regions (auto-discovers via Cloud Billing API; requires GCP_API_KEY)
POST /v1/ingest/gcp/sync
{ "regions": ["us-central1"] }

# Sync all GCP regions (omit body — auto-discovers)
POST /v1/ingest/gcp/sync
{}
```

**Region discovery priority** (same for all three clouds):
1. `regions` field in request body (explicit override)
2. `AWS_REGIONS` / `AZURE_REGIONS` / `GCP_REGIONS` env var (operator pin)
3. Dynamic discovery from the provider's own pricing/billing API (default)

### Cost Resolution

```bash
POST /v1/cost/resolve
Content-Type: application/json
{
  "provider":      "aws",          # aws | azure | gcp
  "region":        "us-east-1",
  "service":       "compute",      # compute | database | storage | serverless
  "resource_type": "vm",
  "instance_type": "m5.xlarge",
  "billing_model": "hourly",       # hourly | usage-based
  "os":            "linux",        # linux | windows  (compute only)
  "quantity":      2,
  "hours":         730             # 730 = full month
}
```

Response:

```json
{
  "provider":    "aws",
  "region":      "us-east-1",
  "instance_type": "m5.xlarge",
  "unit_price":  0.192,
  "currency":    "USD",
  "total_cost":  280.32,
  "unit":        "hour"
}
```

Batch endpoint: `POST /v1/cost/resolve/batch` — same shape, accepts an array.

### Metadata

```
GET /v1/metadata/regions?provider=aws
GET /v1/metadata/services?provider=azure
GET /v1/metadata/resources?provider=gcp&service=compute
```

## MCP Server (AI Assistant Integration)

The MCP server allows AI assistants (Claude Desktop, Anthropic API, etc.) to query pricing data without building payloads manually.

### Available Tools

| Tool | Description |
|------|-------------|
| `resolve_cost` | Calculate unit price and total cost for any cloud resource |
| `get_health` | Check API health and latest pricing version |

> Sync is intentionally **not** exposed via MCP — it is an operator concern, not an AI query.

### Setup with Claude Desktop

Add to `~/Library/Application Support/Claude/claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "cost-engine": {
      "command": "/path/to/cost-engine/bin/mcp",
      "env": {
        "API_URL": "http://localhost:9090"
      }
    }
  }
}
```

Or via Docker:

```json
{
  "mcpServers": {
    "cost-engine": {
      "command": "docker",
      "args": ["run", "--rm", "-i",
               "-e", "API_URL=http://host.docker.internal:9090",
               "gauravmishra0/cost-engine:stable-mcp"]
    }
  }
}
```

### Usage via Anthropic Python SDK

No payload construction needed — the SDK discovers tools automatically via the MCP handshake:

```python
import anthropic

client = anthropic.Anthropic()

response = client.beta.messages.create(
    model="claude-opus-4-5",
    max_tokens=1024,
    betas=["mcp-client-2025-04-04"],
    mcp_servers=[
        {
            "type": "stdio",
            "command": "./bin/mcp",          # or docker run ...
            "env": {"API_URL": "http://localhost:9090"},
            "name": "cost-engine",
        }
    ],
    messages=[
        {
            "role": "user",
            "content": "What is the hourly cost of an m5.xlarge in us-east-1?"
        }
    ],
)
print(response.content)
```

Claude automatically calls `resolve_cost` with the right arguments and returns the formatted price.

### Build the MCP binary

```bash
CGO_ENABLED=0 go build -o bin/mcp cmd/mcp/main.go
```

## Configuration Reference

### Environment Variables

| Variable | Default | Description |
|----------|---------|-------------|
| `DB_HOST` | `localhost` | PostgreSQL host |
| `DB_PORT` | `5432` | PostgreSQL port |
| `DB_USER` | `postgres` | Database user |
| `DB_PASSWORD` | — | Database password |
| `DB_NAME` | `pricing` | Database name |
| `DB_SSL_MODE` | `disable` | `disable` \| `require` |
| `API_PORT` | `9090` | HTTP server port |
| `LOG_LEVEL` | `info` | `debug` \| `info` \| `warn` \| `error` |
| `INGEST_BATCH_SIZE` | `2000` | Records per DB batch write |
| `INGEST_STREAM_BUFFER_KB` | `64` | Streaming read buffer (KB) |
| `GCP_API_KEY` | — | Google Cloud Billing API key (GCP sync only) |
| `AWS_REGIONS` | _(auto-discover)_ | Comma-separated AWS regions to pin |
| `AZURE_REGIONS` | _(auto-discover)_ | Comma-separated Azure regions to pin |
| `GCP_REGIONS` | _(auto-discover)_ | Comma-separated GCP regions to pin |
| `AWS_DISCOVERY_MODE` | `curated` | `curated` \| `dynamic` \| `custom` |
| `GCP_DISCOVERY_MODE` | `curated` | `curated` \| `dynamic` \| `custom` |
| `SYNC_ENABLED` | `false` | Enable cron-based auto sync |
| `SYNC_SCHEDULE` | `@daily` | Cron expression, e.g. `0 2 * * *` |
| `API_URL` | `http://localhost:9090` | MCP server → API URL |

### Service Discovery Modes (AWS & GCP)

| Mode | Behaviour |
|------|-----------|
| `curated` | 48 hand-picked AWS / 4 verified GCP services (default, fast) |
| `dynamic` | Auto-discover all services from provider index (slow, comprehensive) |
| `custom` | Use `AWS_SERVICES` / `GCP_SERVICES` env var (comma-separated) |

## Project Structure

```
cost-engine/
├── cmd/
│   ├── api/main.go          # HTTP API entry point
│   └── mcp/main.go          # MCP server (stdio JSON-RPC)
├── internal/
│   ├── api/
│   │   ├── router.go        # Route definitions
│   │   └── handlers/
│   │       ├── aws_sync.go  # AWS sync + region discovery
│   │       ├── azure_sync.go
│   │       ├── gcp_sync.go
│   │       ├── resolve_cost.go
│   │       ├── health.go
│   │       ├── status.go
│   │       ├── metadata.go
│   │       ├── batch.go
│   │       └── config.go    # Ingestion config (env vars)
│   ├── database/
│   │   ├── db.go            # Repository
│   │   ├── schema.go        # DDL + models
│   │   ├── candidate_store.go
│   │   ├── metadata_queries.go
│   │   └── version_state.go
│   ├── ingestion/
│   │   ├── aws.go           # AWS streaming adapter
│   │   ├── azure.go         # Azure adapter
│   │   ├── gcp.go           # GCP adapter
│   │   ├── gcp_adapter.go
│   │   └── normalizer.go
│   ├── pricing/
│   │   ├── engine.go        # Cost resolution engine
│   │   ├── calculator.go
│   │   ├── eligibility.go
│   │   ├── gcp_eligibility.go
│   │   ├── selector.go
│   │   └── types.go
│   └── logger/logger.go
├── pkg/mcp/server.go        # MCP server client (resolve_cost, get_health)
├── migrations/
│   └── 002_add_provider_to_versions.sql
├── scripts/setup_database.sh
├── docker-compose.yml
├── Dockerfile.api
├── Makefile
└── go.mod
```

## Development

### Build

```bash
make build          # bin/api
make test           # go test ./...
make fmt            # go fmt ./...
make lint           # go vet ./...
```

### Database

```bash
make db-setup       # initialise schema
make db-reset       # drop + recreate (destructive)
make db-connect     # psql shell
```

### Docker

```bash
make docker-build   # build image
make docker-up      # docker compose up -d
make docker-down    # docker compose down
make docker-logs    # follow logs
```

## Provider-Scoped Versioning

Each cloud provider maintains its own independent pricing version per day:

```sql
SELECT provider, version_date, status, ingested_rows
FROM pricing_versions
WHERE version_date = '2026-03-01';

 provider | version_date | status | ingested_rows
----------+--------------+--------+--------------
 aws      | 2026-03-01   | active | 285400
 azure    | 2026-03-01   | active | 142800
 gcp      | 2026-03-01   | active | 18600
```

Version lifecycle: `in_progress` → `active` (all data committed) or `failed` (error). Partial success (some services synced, others failed) is committed as `active` with a warning log.

## Automated Sync

```bash
# .env or docker-compose environment
SYNC_ENABLED=true
SYNC_SCHEDULE=0 2 * * *   # 2 AM daily

# Optional: pin regions to avoid full discovery on each run
AWS_REGIONS=us-east-1,us-west-2,eu-west-1
AZURE_REGIONS=eastus,westeurope,southeastasia
GCP_REGIONS=us-central1,europe-west1,asia-east1
```

## Troubleshooting

**API not responding**
```bash
curl http://localhost:9090/v1/health
docker logs cost-engine-api -f
```

**GCP sync fails with `missing_api_key`**
- Set `GCP_API_KEY` in your environment
- The key needs the **Cloud Billing API** enabled in Google Cloud Console

**AWS sync is slow**
- Default mode (`curated`) syncs 48 services × all regions — expect 10–30 min for a full sync
- Pin regions with `AWS_REGIONS` to speed up: `AWS_REGIONS=us-east-1,us-west-2`
- Region-specific endpoints are used automatically (~8 MB/region vs 1.5 GB global)

**Partial sync failures**
- Sync succeeds if at least one service/region returned data
- Check structured logs for per-service errors: `docker logs cost-engine-api 2>&1 | grep '"level":"ERROR"'`

**Database connection issues**
```bash
psql -h localhost -U postgres -d pricing -c "SELECT 1"
./scripts/setup_database.sh --reset   # nuke and recreate
```

## License

MIT License — see LICENSE for details.
