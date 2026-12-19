-- Rename the seeded break-glass local account from the original product name
-- (ARTEX) to GO PRO. The row keeps its password hash, id and timestamps; if a
-- GO PRO row already exists (for example after a manual rename) the ARTEX row
-- is left untouched so the case-insensitive unique index cannot conflict.
UPDATE users
SET username = 'GO PRO',
    display_name = 'GO PRO'
WHERE lower(username) = 'artex'
  AND NOT EXISTS (SELECT 1 FROM users WHERE lower(username) = 'go pro');
