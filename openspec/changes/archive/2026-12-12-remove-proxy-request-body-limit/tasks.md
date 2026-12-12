## 1. Implementation

- [x] 1.1 Separate budget floors from fixed request sizes and use budget admission for model HTTP bodies, multipart and Responses WebSocket input.
- [x] 1.2 Remove duplicate request limits from Responses, compact, replay and upstream translation.
- [x] 1.3 Use Go 1.26.12 for the HTTP and multipart standard library fixes in both build paths.

## 2. Verification

- [x] 2.1 Exercise large requests, pressure, release and independent operation limits with loopback tests.
- [x] 2.2 Run project checks, synchronize the runtime contract and operating notes, and archive the change.
