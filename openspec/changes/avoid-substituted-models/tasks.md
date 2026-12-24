## 1. Implementation

- [x] 1.1 Read `top_p`, store the latest value per account and model, and derive the verdict.
- [x] 1.2 Prefer accounts without a substitute for new Astra work and move existing chats once.
- [x] 1.3 Ask substituted accounts without traffic, and add the setting.
- [x] 1.4 Show affected accounts in the accounts API and the dashboard.

## 2. Verification

- [x] 2.1 Unit, migration, route, WebSocket and dashboard tests.
- [ ] 2.2 Gates, strict OpenSpec validation and release notes.
