## 1. Implementation

- [x] 1.1 Domain: group-admin flag, own limits and their merge with the group's, masked account labels, group-admin key page scope.
- [x] 1.2 SQLite migration 56, key reads and writes, merged limit sync, clearing on group changes.
- [x] 1.3 Admin key API fields and the session role.
- [x] 1.4 Group-admin use case and routes under `/api/key-reports/group`.
- [x] 1.5 Dashboard: group dashboard, key page group mode, admin key editor switch and own limits.

## 2. Verification

- [x] 2.1 Unit, store and route tests; dashboard tests; contract test on the built binary.
- [x] 2.2 Gates, strict OpenSpec validation, browser check and release notes.
