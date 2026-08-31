-- Version 10 changes runtime behavior: internal Claude calls now use safe
-- mode, so they cannot trigger project hooks. Historical cleanup is kept out
-- of the portable migration because old rows have no durable internal-only
-- marker; guessing from user-controlled title text could archive real work.
SELECT 1;
