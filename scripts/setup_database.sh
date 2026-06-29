#!/bin/bash

#############################################
# Cost Engine Database Setup Script
#############################################
# 
# Purpose: Initialize PostgreSQL database with schema and migrations
# 
# Usage:
#   ./scripts/setup_database.sh [OPTIONS]
#
# Options:
#   --host HOST        Database host (default: localhost)
#   --port PORT        Database port (default: 5432)
#   --user USER        Database user (default: $USER)
#   --db NAME          Database name (default: pricing)
#   --password PASS    Database password (default: none)
#   --reset            Drop and recreate database (destructive!)
#   --help             Show this help
#
# Examples:
#   ./scripts/setup_database.sh
#   ./scripts/setup_database.sh --host localhost --user postgres --db pricing
#   ./scripts/setup_database.sh --reset  # Warning: deletes all data!
#
#############################################

set -e

# Default values
DB_HOST="${DB_HOST:-localhost}"
DB_PORT="${DB_PORT:-5432}"
DB_USER="${DB_USER:-$USER}"
DB_NAME="${DB_NAME:-pricing}"
DB_PASSWORD="${DB_PASSWORD:-}"
RESET_DB=false

# Color codes
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
NC='\033[0m' # No Color

# Parse arguments
while [[ $# -gt 0 ]]; do
    case $1 in
        --host)
            DB_HOST="$2"
            shift 2
            ;;
        --port)
            DB_PORT="$2"
            shift 2
            ;;
        --user)
            DB_USER="$2"
            shift 2
            ;;
        --db)
            DB_NAME="$2"
            shift 2
            ;;
        --password)
            DB_PASSWORD="$2"
            shift 2
            ;;
        --reset)
            RESET_DB=true
            shift
            ;;
        --help)
            head -n 30 "$0" | grep "^#" | sed 's/^# //' | sed 's/^#//'
            exit 0
            ;;
        *)
            echo -e "${RED}Unknown option: $1${NC}"
            echo "Run with --help for usage"
            exit 1
            ;;
    esac
done

# Build connection string
if [ -z "$DB_PASSWORD" ]; then
    PSQL_CMD="psql -h $DB_HOST -p $DB_PORT -U $DB_USER"
else
    export PGPASSWORD="$DB_PASSWORD"
    PSQL_CMD="psql -h $DB_HOST -p $DB_PORT -U $DB_USER"
fi

echo -e "${BLUE}========================================${NC}"
echo -e "${BLUE}Cost Engine Database Setup${NC}"
echo -e "${BLUE}========================================${NC}"
echo -e "Host:     ${GREEN}$DB_HOST:$DB_PORT${NC}"
echo -e "User:     ${GREEN}$DB_USER${NC}"
echo -e "Database: ${GREEN}$DB_NAME${NC}"
echo ""

# Test connection
echo -e "${YELLOW}→ Testing database connection...${NC}"
if ! $PSQL_CMD -d postgres -c "SELECT 1" > /dev/null 2>&1; then
    echo -e "${RED}✗ Failed to connect to PostgreSQL${NC}"
    echo -e "${RED}  Check that PostgreSQL is running and credentials are correct${NC}"
    exit 1
fi
echo -e "${GREEN}✓ Connected to PostgreSQL${NC}"

# Reset database if requested
if [ "$RESET_DB" = true ]; then
    echo ""
    echo -e "${YELLOW}⚠ RESET MODE: This will delete all data!${NC}"
    read -p "Are you sure? (yes/no): " -r
    if [[ ! $REPLY =~ ^[Yy][Ee][Ss]$ ]]; then
        echo "Aborted."
        exit 0
    fi
    
    echo -e "${YELLOW}→ Dropping database $DB_NAME...${NC}"
    $PSQL_CMD -d postgres -c "DROP DATABASE IF EXISTS $DB_NAME;" 2>/dev/null || true
    echo -e "${GREEN}✓ Database dropped${NC}"
fi

# Create database if it doesn't exist
echo ""
echo -e "${YELLOW}→ Creating database $DB_NAME (if not exists)...${NC}"
$PSQL_CMD -d postgres -c "CREATE DATABASE $DB_NAME;" 2>/dev/null || echo -e "${BLUE}  Database already exists${NC}"

# Enable UUID extension
echo -e "${YELLOW}→ Enabling UUID extension...${NC}"
$PSQL_CMD -d $DB_NAME -c "CREATE EXTENSION IF NOT EXISTS \"uuid-ossp\";" > /dev/null
echo -e "${GREEN}✓ UUID extension enabled${NC}"

# Create initial schema
echo ""
echo -e "${YELLOW}→ Creating database schema...${NC}"
$PSQL_CMD -d $DB_NAME <<'EOF'
-- pricing_versions table: tracks pricing data versions per provider
CREATE TABLE IF NOT EXISTS pricing_versions (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider VARCHAR(50) NOT NULL,
    version_date DATE NOT NULL,
    fetched_at TIMESTAMP NOT NULL DEFAULT NOW(),
    ingested_rows BIGINT,
    status VARCHAR(50) NOT NULL DEFAULT 'in_progress',
    error_msg TEXT,
    created_at TIMESTAMP NOT NULL DEFAULT NOW(),
    CONSTRAINT pricing_versions_provider_date_unique UNIQUE (provider, version_date)
);

CREATE INDEX IF NOT EXISTS idx_pricing_versions_provider ON pricing_versions(provider);
CREATE INDEX IF NOT EXISTS idx_pricing_versions_version_date ON pricing_versions(version_date DESC);
CREATE INDEX IF NOT EXISTS idx_pricing_versions_status ON pricing_versions(status);

-- prices table: stores actual pricing data
CREATE TABLE IF NOT EXISTS prices (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    pricing_version_id UUID NOT NULL REFERENCES pricing_versions(id) ON DELETE CASCADE,
    provider VARCHAR(50) NOT NULL,
    service VARCHAR(100) NOT NULL,
    resource_type VARCHAR(100) NOT NULL,
    billing_model VARCHAR(50) NOT NULL,
    region VARCHAR(100) NOT NULL,
    instance_type VARCHAR(255) NOT NULL,
    sku VARCHAR(255) NOT NULL,
    unit VARCHAR(100) NOT NULL,
    unit_price NUMERIC(18, 10) NOT NULL,
    currency VARCHAR(10) DEFAULT 'USD',
    attributes JSONB,
    created_at TIMESTAMP NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_prices_provider_service ON prices(provider, service);
CREATE INDEX IF NOT EXISTS idx_prices_region_resource ON prices(region, resource_type);
CREATE INDEX IF NOT EXISTS idx_prices_instance_type ON prices(instance_type);
CREATE INDEX IF NOT EXISTS idx_prices_sku ON prices(sku);
CREATE INDEX IF NOT EXISTS idx_prices_version ON prices(pricing_version_id);
CREATE INDEX IF NOT EXISTS idx_prices_attributes ON prices USING GIN (attributes);

-- service_metadata table: tracks available services per provider
CREATE TABLE IF NOT EXISTS service_metadata (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    provider VARCHAR(50) NOT NULL,
    service VARCHAR(100) NOT NULL,
    resource_type VARCHAR(100) NOT NULL,
    billing_model VARCHAR(50) NOT NULL,
    regions TEXT[] NOT NULL,
    last_updated TIMESTAMP NOT NULL DEFAULT NOW(),
    UNIQUE(provider, service, resource_type, billing_model)
);

CREATE INDEX IF NOT EXISTS idx_service_metadata_provider ON service_metadata(provider);
EOF

echo -e "${GREEN}✓ Schema created${NC}"

# Apply migrations
echo ""
echo -e "${YELLOW}→ Applying migrations...${NC}"

MIGRATIONS_DIR="migrations"
if [ ! -d "$MIGRATIONS_DIR" ]; then
    echo -e "${YELLOW}  No migrations directory found, skipping${NC}"
else
    MIGRATION_COUNT=0
    for migration in $(ls $MIGRATIONS_DIR/*.sql 2>/dev/null | sort); do
        MIGRATION_NAME=$(basename $migration)
        echo -e "${BLUE}  Applying: $MIGRATION_NAME${NC}"
        $PSQL_CMD -d $DB_NAME -f "$migration" > /dev/null
        MIGRATION_COUNT=$((MIGRATION_COUNT + 1))
    done
    
    if [ $MIGRATION_COUNT -eq 0 ]; then
        echo -e "${YELLOW}  No migrations found${NC}"
    else
        echo -e "${GREEN}✓ Applied $MIGRATION_COUNT migration(s)${NC}"
    fi
fi

# Verify setup
echo ""
echo -e "${YELLOW}→ Verifying setup...${NC}"

# Check tables
TABLES=$($PSQL_CMD -d $DB_NAME -t -c "SELECT COUNT(*) FROM information_schema.tables WHERE table_schema = 'public';")
echo -e "${GREEN}✓ Tables: $TABLES${NC}"

# Check indexes
INDEXES=$($PSQL_CMD -d $DB_NAME -t -c "SELECT COUNT(*) FROM pg_indexes WHERE schemaname = 'public';")
echo -e "${GREEN}✓ Indexes: $INDEXES${NC}"

# Show table stats
echo ""
echo -e "${BLUE}Database Statistics:${NC}"
$PSQL_CMD -d $DB_NAME <<'EOF'
SELECT 
    schemaname,
    tablename,
    pg_size_pretty(pg_total_relation_size(schemaname||'.'||tablename)) AS size,
    (SELECT COUNT(*) FROM pricing_versions) AS versions,
    (SELECT COUNT(*) FROM prices) AS prices
FROM pg_tables 
WHERE schemaname = 'public' 
AND tablename IN ('pricing_versions', 'prices')
ORDER BY tablename;
EOF

echo ""
echo -e "${GREEN}========================================${NC}"
echo -e "${GREEN}✓ Database setup complete!${NC}"
echo -e "${GREEN}========================================${NC}"
echo ""
echo -e "Connection details:"
echo -e "  ${BLUE}psql -h $DB_HOST -p $DB_PORT -U $DB_USER -d $DB_NAME${NC}"
echo ""
