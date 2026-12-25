-- +goose Up
-- Eddy pets.food：寵物飽食度 0–100，新寵物與舊資料預設 50。
ALTER TABLE character_pets ADD COLUMN IF NOT EXISTS food INT NOT NULL DEFAULT 50;

-- +goose Down
ALTER TABLE character_pets DROP COLUMN IF EXISTS food;
