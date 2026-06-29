-- Migration: Add provider field to pricing_versions for provider-scoped versioning
-- This prevents conflicts when multiple clouds sync on the same day

-- Step 1: Add provider column (nullable initially to handle existing data)
ALTER TABLE pricing_versions ADD COLUMN IF NOT EXISTS provider VARCHAR(50);

-- Step 2: Set default provider for any existing rows
UPDATE pricing_versions SET provider = 'unknown' WHERE provider IS NULL;

-- Step 3: Make provider NOT NULL after backfill
ALTER TABLE pricing_versions ALTER COLUMN provider SET NOT NULL;

-- Step 4: Drop old unique constraint if it exists
ALTER TABLE pricing_versions DROP CONSTRAINT IF EXISTS pricing_versions_version_date_key;

-- Step 5: Add new composite unique constraint
ALTER TABLE pricing_versions 
  ADD CONSTRAINT pricing_versions_provider_date_unique 
  UNIQUE (provider, version_date);

-- Step 6: Add index on provider for fast provider-specific queries
CREATE INDEX IF NOT EXISTS idx_pricing_versions_provider ON pricing_versions(provider);

-- Verify migration
-- SELECT provider, version_date, status, ingested_rows FROM pricing_versions ORDER BY created_at DESC LIMIT 10;
