---
"server": patch
---

Connection logs now record a server refusing a person's working sign-in with 403, and a sign-in missing a permission, instead of recording nothing. The check after sign-in also names whether the server refused the credential or the account's permission.
