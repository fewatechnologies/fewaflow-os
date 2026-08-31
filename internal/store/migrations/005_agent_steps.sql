-- An agent's own self-reported plan and current branch — no relationship to
-- Claude's internal transcript-id system (see the design doc for why that
-- correlation was deliberately avoided). All additive, safe defaults.
ALTER TABLE agents ADD COLUMN steps_json TEXT;
ALTER TABLE agents ADD COLUMN steps_done INTEGER NOT NULL DEFAULT 0;
ALTER TABLE agents ADD COLUMN branch TEXT;
