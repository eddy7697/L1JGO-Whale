-- +goose Up
-- Rank in the player's saved inventory. Legacy rows and newly appended
-- items with rank zero follow the ranked snapshot in insertion order.
ALTER TABLE character_items ADD COLUMN sort_order INTEGER NOT NULL DEFAULT 0;

-- +goose Down
ALTER TABLE character_items DROP COLUMN sort_order;
