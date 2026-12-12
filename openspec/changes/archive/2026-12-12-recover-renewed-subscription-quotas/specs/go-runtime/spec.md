## MODIFIED Requirements

### Requirement: Recover quota-blocked accounts after provider-side resets
Fresh usage refresh SHALL recover quota-blocked ChatGPT accounts when the backend explicitly reports `rate_limit.allowed=true` and `limit_reached=false` and all governing quota windows are complete and available. Recovery SHALL NOT require a changed reset deadline, a prior exhausted sample or a legacy block timestamp. It SHALL preserve account incarnation, newer provider outcomes and administrator policy.

#### Scenario: A provider reset keeps the same deadline
- **WHEN** a `rate_limited` or `quota_exceeded` account receives a fresh complete available snapshot with explicit backend permission
- **AND** reset deadlines remain unchanged or absent
- **THEN** the account becomes active after that snapshot is accepted
- **AND** no paid probe, reset redemption or accounting reset is performed

#### Scenario: Polls already saved the restored allowance
- **WHEN** quota rows already show zero used while the account remains blocked
- **AND** the next accepted snapshot explicitly permits usage and confirms complete available governing windows
- **THEN** that poll restores the account even without a stored refusal timestamp

#### Scenario: A renewed paid period replaces stale quota windows
- **WHEN** a blocked account reports a known paid plan, explicit permission and a complete available weekly-only allowance or both primary and weekly allowances
- **THEN** the poll SHALL retire obsolete free monthly windows and obsolete daily or mislabeled primary windows superseded by the weekly-only allowance, even if a previous poll already saved the paid plan
- **AND** an exact seven-day lone primary from the provider SHALL count as a complete weekly-only layout
- **AND** recovery SHALL respect a newer refusal, retain financial and quota history and permit ordinary account selection again

#### Scenario: A paid subscription returns after a confirmed Free period
- **WHEN** a confirmed Free account returns to a known paid plan with a complete available paid layout and a future weekly reset
- **THEN** the renewed plan and fresh allowance SHALL be sufficient recovery evidence in the absence of an explicit denial
- **AND** an incomplete first poll or an unsuccessful probe SHALL preserve the pending transition for a later complete poll unless a newer refusal, denial or exhausted allowance intervenes

#### Scenario: An elapsed weekly window advances after renewal
- **WHEN** a complete available paid weekly-only snapshot advances an elapsed weekly reset into the future by at least one minute
- **THEN** an obsolete daily primary SHALL NOT prevent natural recovery without permission flags

#### Scenario: A manual probe succeeds after the quota refusal
- **WHEN** a quota-blocked account completes an administrator's pinned probe with known settled usage and a fresh complete available usage observation
- **THEN** the probe MAY supply the positive evidence when permission flags are absent, limited to the same account incarnation and pre-probe outcome
- **AND** a failed probe, an unsettled bill, an explicit denial or an exhausted window SHALL NOT supply that evidence

#### Scenario: Percentages alone are insufficient
- **WHEN** no natural reset, confirmed renewal, settled successful probe or explicit permission exists, or a governing window is missing, incomplete or exhausted
- **THEN** the account stays blocked even if another window shows 100% remaining

#### Scenario: Explicit denial overrides reset evidence
- **WHEN** a fresh snapshot explicitly reports `allowed=false` or `limit_reached=true`
- **THEN** ordinary usage refresh does not recover that account even if a reset deadline advanced

#### Scenario: Concurrent policy and newer provider outcomes win
- **WHEN** a newer provider outcome, a newer usage denial, a newer direct quota observation, incarnation change, pause, deactivation, reauthentication requirement or egress restriction appears during refresh
- **THEN** the stale recovery attempt cannot overwrite that state
- **AND** an active account is never made quota-blocked merely by polling
