---
"server": patch
---

Sign-up through `auth.login` no longer looks up whether the email already has an account. Every sign-up opens the hosted sign-up screen, so the response no longer reveals which emails are registered. Someone who already has an account and starts from the sign-up page is told the email is taken and can sign in from there.
