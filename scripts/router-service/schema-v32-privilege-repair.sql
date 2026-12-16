-- Schema replay preserves explicit privileges on existing objects. Remove all
-- non-read table privileges from PUBLIC and the normal service on protected
-- custody and receipt state. Named third-party grants are not silently removed:
-- the invariant fails and rolls back until an authorized owner resolves them.
REVOKE INSERT,UPDATE,DELETE,TRUNCATE,REFERENCES,TRIGGER ON TABLE
 router.task_transfer_custody,router.task_transfer_legacy_audit,
 router.task_transfer_lane_guard,router.receipt_check_generation,
 router.receipt_check_epoch FROM PUBLIC,router_service;
