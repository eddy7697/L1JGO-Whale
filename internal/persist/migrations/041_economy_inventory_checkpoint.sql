-- +goose Up
-- Old WAL rows cannot tell which participant was already saved. Do not guess.
-- Upgrade after a successful graceful shutdown of the old server.
-- +goose StatementBegin
DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM economic_wal WHERE NOT processed) THEN
        RAISE EXCEPTION 'Unprocessed legacy economic WAL: reconcile it before upgrading; partial inventory saves cannot be safely inferred';
    END IF;
END $$;
-- +goose StatementEnd

ALTER TABLE economic_wal
    ADD COLUMN from_saved BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN to_saved BOOLEAN NOT NULL DEFAULT FALSE,
    ADD COLUMN item_snapshot JSONB;

-- +goose Down
ALTER TABLE economic_wal DROP COLUMN item_snapshot, DROP COLUMN to_saved, DROP COLUMN from_saved;
