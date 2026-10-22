# WhatsApp Adapter

## Scope and Architecture
The `internal/whatsapp` package provides a typed, resilient bridge adapter on top of `go.mau.fi/whatsmeow`. It implements `domain.WhatsAppPort` and `domain.PairingPort`.

### Key Responsibilities
- Offline construction: `New(...)` does not establish network connections.
- Persistent caller IDs: `AllocateSendID()` generates a unique WhatsApp message ID; callers persist this ID before transmitting over the network.
- Synchronous durable admission: Inbound messages are processed via `AddEventHandlerWithSuccessStatus`. Messages are only acknowledged (ACKed) after durable sink commit.
- Deterministic normalization across delivery paths: the same message arrives live over the stream and again inside a history sync. Both must normalize to identical bytes, because admission keys them to one inbox row and only accepts a repeat when the stored digest matches. The raw envelope and metadata therefore carry only what both paths can produce - no `partial` flag, no LID/PN alternate address, no device-qualified sender JID.
- Admission diagnostics: a store rejection is logged as its own code (`admission_conflict`, `admission_saturated`, `admission_busy`, `admission_canceled`) rather than the generic `admission_failed`, so an identity mismatch is distinguishable from a storage fault without logging the error text.
- Owner-other-device events: Events from other linked devices (`EventFromMe`) are retained and attributed rather than blanket-dropped.
- Pairing: `BeginQR` and `BeginPhoneCode` provide dedicated pairing channels. Secrets are bounded and never leaked to logs or public chat rooms.
- Mutation limits: Message edits enforce a conservative 15-minute window; revokes enforce ownership and window constraints.
- Diagnostic logging: Logging uses structured `slog` with sanitized codes; raw stanzas, QR codes, pairing codes, and tokens are strictly excluded.
