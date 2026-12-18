---
"server": minor
"admin": minor
"dashboard": patch
---

Staff now set each project's chat transcript mode on the Chat transcript backfills page of the admin dashboard, and the database stores it. Open an organization to see its projects, their mode and how much of each is encrypted. Move one project or all of them to shadow mode, then to encrypted mode once every message is sealed, which the server checks first. Every change is recorded for staff. The `GRAM_CHAT_TRANSCRIPT_SHADOW_PROJECT_IDS` setting only carries over the projects it lists, for one release. `GRAM_CHAT_TRANSCRIPT_ENCRYPTED_PROJECT_IDS` and the `chat-transcript-shadow` and `chat-transcript-encrypted` PostHog flags are gone.
