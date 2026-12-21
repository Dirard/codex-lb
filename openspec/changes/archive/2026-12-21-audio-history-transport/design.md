# Design

After owner resolution, the proxy loads the already authorized lazy history
when an owner exists and marks the parsed request as audio-bearing when any
stored item contains `input_audio`. The existing transport policy then applies
the same WebSocket rule used for audio in the current request.

The history is loaded only after ownership and account scope have been checked.
An unreadable history keeps existing behavior and does not create a new account
or transport fallback.
