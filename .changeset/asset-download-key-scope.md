---
"server": patch
---

Require the `producer` API key scope, project binding validation, and project-level RBAC read checks on `assets.serveOpenAPIv3`, `assets.serveFunction`, `assets.serveChatAttachment`, and `assets.createSignedChatAttachmentURL`. Apply sensitive-content session restrictions on chat attachment reads and signed URL creation, and reject principal-backed agent credentials on chat attachment routes.
