BEGIN;

-- Freeze Ledger Transaction composition at commit: new Entries are allowed only
-- while the parent transactions row is still in the open database transaction.
-- pg_xact_status(xmin) covers savepoint/subxid inserts; raw xmin equality does not.
CREATE FUNCTION forbid_entries_on_committed_transaction() RETURNS trigger
LANGUAGE plpgsql AS $$
DECLARE
    parent_status text;
BEGIN
    SELECT pg_xact_status(t.xmin::text::xid8)
      INTO parent_status
      FROM transactions t
     WHERE t.id = NEW.transaction_id;

    IF NOT FOUND THEN
        -- Missing parent: defer to the foreign key.
        RETURN NEW;
    END IF;

    IF parent_status IS DISTINCT FROM 'in progress' THEN
        RAISE EXCEPTION 'ledger transaction % is committed; entries cannot be added', NEW.transaction_id
            USING ERRCODE = 'restrict_violation';
    END IF;

    RETURN NEW;
END;
$$;

CREATE TRIGGER entries_require_open_transaction
    BEFORE INSERT ON entries
    FOR EACH ROW EXECUTE FUNCTION forbid_entries_on_committed_transaction();

COMMIT;
