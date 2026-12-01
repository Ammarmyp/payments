# PostgreSQL-enforced ledger invariants

Wallet keeps double-entry correctness and ledger immutability in PostgreSQL (deferred balance/non-empty checks on Ledger Transactions and Entries, append-only UPDATE/DELETE triggers, and a BEFORE INSERT guard that freezes Entry composition once the parent Ledger Transaction commits) rather than relying on application checks alone, so buggy or concurrent writers cannot commit an invalid or rewritten ledger. Corrections are new reversing Ledger Transactions, never updates, deletes, or late inserts onto past rows.
