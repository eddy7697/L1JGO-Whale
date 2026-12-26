-- +goose Up
-- Eddy characters.bookmark_capacity：記憶座標 50 起，每次加 5，上限 125。
ALTER TABLE characters ADD COLUMN IF NOT EXISTS bookmark_capacity INT NOT NULL DEFAULT 50;

-- +goose Down
ALTER TABLE characters DROP COLUMN IF EXISTS bookmark_capacity;
