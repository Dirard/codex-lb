## MODIFIED Requirements

### Requirement: An account that gets a substituted model is recognized and avoided

ChatGPT can answer a model name with a weaker model on some accounts. The runtime SHALL recognize this by `top_p` in the response object of successful answers: a value of 1 or more is full, a lower one is reduced. Only answers of ChatGPT accounts with output tokens SHALL count. Requests with audio, also in their history, requests whose earlier turns only the provider knows, and requests that set `top_p` SHALL NOT count.

The runtime SHALL store the latest value per account, account generation and model, judged by when the request was sent, and since when it has been full or reduced. A failure to store it SHALL NOT affect the answer, its accounting or its ownership. An account gets a substitute for a model when its latest value is reduced, not older than 24 hours and of its current generation, and some account, itself included, answered the same model with a full value within the last 30 days. An older value or one of a former generation says nothing about the account. Without such an answer from any account nothing SHALL be reported.

The setting `avoidSubstitutedModels` SHALL be on by default. While it is on, the following SHALL hold for models whose name ends in `-astra`:

- New work SHALL NOT select an account that gets a substitute while another eligible account with free capacity remains. This SHALL come before manual priorities, resets, affinity and the routing strategy, and SHALL NOT refuse or delay a request.
- A turn of a chat whose account gets a substitute SHALL be sent to an account whose latest value is full, not older than 24 hours and of its current generation, when one within the reallocation thresholds of sticky sessions is free at once. The conversation SHALL be rebuilt by the rules of a quota replay before anything is sent. A request that was sent SHALL NOT be repeated because of a substitution.
- The chat SHALL stay on its account when that account is sticky-only, when the request or the response it names is bound to the account, when the conversation requires a capability, when the turn is a compaction, or when the conversation cannot be rebuilt. It SHALL also stay when its account is not eligible for new work itself, so that a turn refused by the other account can return, and SHALL NOT move to a sticky-only account or, with audio, to one known to refuse audio.
- A moved turn that the other account refuses SHALL be able to return to the account that holds the chat with that account's admission rights, recovery reserve included.
- When a moved turn fails without a refusal of quota or audio, the chat SHALL stay on its account for five minutes, so that the client's retry is answered there, and no other chat SHALL be moved to the account that failed.
- No chat SHALL be moved to an account that a chat left because of a substitute within the last three hours, so that values that change back and forth do not move chats each time.
- An active account that got a substitute, has subscription quota or purchased credits left, and has not answered the model for three hours SHALL get one short text request, accounted like a warm-up. A failed one SHALL NOT be repeated for 30 minutes. Other active accounts SHALL NOT be asked.

Models with other names SHALL only be reported, except that paused accounts are asked about them as follows.

While the setting is on, a paused account SHALL be asked with the same short text request about every model, Astra or not, that its current generation has answered and that some account, itself included, answered with a full value within the last 30 days, whatever its own latest value is and however old it is. It SHALL be asked about a model when it has not answered it for three hours, and at most once in three hours whatever the outcome, except that a restart or update forgets the attempts that got no answer. It SHALL NOT be asked while its last known usage leaves neither subscription quota nor purchased credits. The request SHALL NOT end the pause or give the account other work.

The dashboard SHALL mark an account that gets a substitute in the accounts table with the names of the models, whatever the setting is. The detail sheet SHALL show since when and when each was last seen. The routing settings SHALL offer the setting as a switch.

#### Scenario: A new chat
- **GIVEN** two accounts, one of which answered `gpt-6.3-astra` with a reduced value and the other with a full one
- **WHEN** a new chat asks for `gpt-6.3-astra`
- **THEN** the account with the full value answers it, whatever the routing strategy prefers

#### Scenario: A chat that already runs on the affected account
- **WHEN** the next turn names the previous response of the affected account
- **THEN** the account with the full value receives the whole conversation once, without the encrypted reasoning of the former account
- **AND** the chat stays there

#### Scenario: Nobody else can answer
- **WHEN** every permitted account gets a substitute, or the others are exhausted or busy
- **THEN** the affected account answers without an error and without waiting for the others

#### Scenario: The other account fails
- **GIVEN** a chat on the affected account
- **WHEN** its next turn is sent to the account with the full value and fails there with 503
- **THEN** the client's retry is answered by the affected account

#### Scenario: The value changes back and forth
- **WHEN** two accounts answer in turn with a full and a reduced value every few minutes
- **THEN** a chat moves once and then stays on the second account

#### Scenario: The mark in the dashboard
- **WHEN** an account answers `gpt-6.2-sol` with a reduced value after a full one of the same or another account
- **THEN** the accounts table marks it with `gpt-6.2-sol`, although requests for that model are not steered

#### Scenario: The model never answers with a full value
- **WHEN** every account answers a model with a reduced value
- **THEN** no account is reported and routing does not change

#### Scenario: OpenAI restores the model
- **GIVEN** an affected account that gets no Astra requests any more
- **WHEN** the request after three hours is answered with a full value
- **THEN** the mark disappears and the account gets new Astra chats again

#### Scenario: The operator pauses an affected account
- **GIVEN** a paused account whose last answers of `gpt-6.3-astra` and `gpt-6.2-sol` had a reduced value
- **WHEN** it has not answered them for three hours
- **THEN** it gets one short request for each of them, stays paused and gets no other request
- **AND** a full value removes the mark, a reduced one keeps it with the time of the new check
- **AND** both models are asked about again three hours later, whatever the answers were

#### Scenario: Upgrade from schema 58
- **WHEN** a runtime with schema 59 opens a database of schema 58
- **THEN** it adds the table and the setting while the previous version may still serve, and the setting is on
