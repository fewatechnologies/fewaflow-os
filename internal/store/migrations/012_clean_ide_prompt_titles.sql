-- Some IDEs wrap the real request in a markdown "Context from my IDE setup"
-- preamble. Keep only the explicitly marked request on existing chat cards.
UPDATE tasks
SET title = trim(substr(title, instr(lower(title), '## my request:') + length('## my request:')))
WHERE source LIKE 'chat:%'
  AND lower(title) LIKE '# context from my ide setup:%'
  AND instr(lower(title), '## my request:') > 0
  AND length(trim(substr(title, instr(lower(title), '## my request:') + length('## my request:')))) > 0;
