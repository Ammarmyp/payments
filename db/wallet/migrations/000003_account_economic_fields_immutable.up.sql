BEGIN;

-- Account economic identity is fixed at create. Balances derive from Entries
-- combined with normal_balance; Deposit also trusts currency and kind outside
-- a transaction. Mistakes need a new Account, not an UPDATE.
CREATE FUNCTION forbid_account_economic_field_changes() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.currency IS DISTINCT FROM OLD.currency
        OR NEW.normal_balance IS DISTINCT FROM OLD.normal_balance
        OR NEW.kind IS DISTINCT FROM OLD.kind
        OR NEW.owner_id IS DISTINCT FROM OLD.owner_id THEN
        RAISE EXCEPTION 'account economic fields are immutable'
            USING ERRCODE = 'restrict_violation';
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER accounts_economic_fields_immutable
    BEFORE UPDATE ON accounts
    FOR EACH ROW EXECUTE FUNCTION forbid_account_economic_field_changes();

COMMIT;
