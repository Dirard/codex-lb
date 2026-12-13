## ADDED Requirements

### Requirement: Oversized compact history distinguishes runtime snapshots from instructions

For oversized compact input, only the most recent complete standalone Codex developer snapshot of each supported kind MUST remain mandatory. Earlier clock reminders and terminal session snapshots MAY be omitted. Other developer instructions, system content, tool declarations, goals, plans, configuration and required terminal items SHALL keep their existing protection. Omitted ranges MUST remain marked within the existing compact budget.

#### Scenario: Repeated snapshots fill a long thread
- **WHEN** hundreds of standalone `current_time_reminder` and `command_sessions` snapshots interleaved with ordinary history would make the mandatory set exceed the local compact budget
- **THEN** both standalone compact and HTTP-triggered compact can proceed when the current state fits
- **AND** the latest snapshot of each kind and the required instructions remain in their original order with the tool and terminal state
- **AND** the selected provider receives one request and usage settles once

#### Scenario: Earlier compaction in the same conversation
- **WHEN** an oversized history contains a previous compaction summary
- **THEN** the most recent summary is retained if it fits alongside the required state and omission markers
- **AND** an optional summary that cannot fit does not cause a local refusal
- **AND** a run of ordinary short messages can be kept when its omission marker alone would push the required state or summary over budget

#### Scenario: Similar text does not authorize removal
- **WHEN** a developer message contains an instruction alongside a snapshot, an unknown fragment or a malformed snapshot
- **THEN** it retains normal instruction protection and a genuinely untrimmable request still fails before dispatch with a local compact budget error

#### Scenario: A request already fits
- **WHEN** a history with repeated runtime messages fits the compact budget
- **THEN** compaction preserves the input items unchanged
