# Chat Server — Operational & Design Guardrails

- **`X-User-Id` trust boundary**: `configs/nginx.conf` currently forwards client-supplied `X-User-Id` headers without stripping or edge JWT verification, while Kratos services and `connector` fall back to `X-User-Id` when `Authorization` is absent. Do not expose microservice or `connector` ports directly to untrusted networks, and strip or overwrite `X-User-Id` at the edge before treating it as an authenticated identity.
- **Cross-service write boundary**: Use gRPC for cross-service reads and local transaction + `outbox` → CDC → Kafka `domain_events` for cross-service writes. Never query or mutate another service's MySQL database directly.
- **Friendship status `2` asymmetry**: Wire status `2` ("I blocked peer") intentionally permits `SendMessage` (one-way send) while blocking `CheckOpenSessionAllowed` / `CreateSession`. Do not unify these checks without explicit product approval.
- **Idempotency policy for new write endpoints**:
  - **TokenIdempotency**: Non-repeatable or resource-creating `POST` RPCs must accept `Idempotency-Key` / `client_token` / `client_msg_id` via `internal/infra/idempotency.ExecuteJSON` (MySQL `idempotency_record`).
  - **NaturalIdempotency**: Scalar overwrite `PUT` and `DELETE` RPCs stay naturally idempotent; do not add `idempotency_record` or blind old-value CAS.
  - **StateIdempotency**: One-way state transitions use DB CAS (`RowsAffected > 0`) and return success without re-emitting outbox or push side effects when already in the target terminal state.
  - **AntiIdempotency**: Credential/token issuance endpoints (e.g., login, token refresh) must mint fresh tokens on every call and forbid response replay.
