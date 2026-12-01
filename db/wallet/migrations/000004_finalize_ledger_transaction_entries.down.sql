BEGIN;

DROP TRIGGER IF EXISTS entries_require_open_transaction ON entries;
DROP FUNCTION IF EXISTS forbid_entries_on_committed_transaction();

COMMIT;
