BEGIN;

DROP TRIGGER IF EXISTS accounts_economic_fields_immutable ON accounts;
DROP FUNCTION IF EXISTS forbid_account_economic_field_changes();

COMMIT;
