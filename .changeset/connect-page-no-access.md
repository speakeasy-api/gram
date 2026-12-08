---
"server": patch
"dashboard": patch
---

A person who doesn't have access to a private MCP server now sees a page that says so when they open its connect page, instead of a connect page whose Verify, Connect and tool list could never work. The page tells them to ask their IT administrators for access, offers a Request access button, and shows a reference their administrator can look up in the connection log.

- Someone signed in with a personal account that has no access, whose company account can sign in through their identity provider, is offered "Sign in with your company account" and nothing else.
- Someone approving for an agent that can use the server still gets the connect page, without a tool list of their own, and can approve only for the agent.
- Approving for yourself is refused if your access was removed after the page loaded.
- A person staff blocked gets the same refusal as at sign-in.
- If Speakeasy can't check access, the connect page shows as before. Approving for yourself then asks you to try again, and nothing is approved until the check works.

When the tool preview is refused because the person lacks access to the server or to the connection it uses, the tool list says which, and Speakeasy records it once in the connection log for the administrator and logs it, as Verify already did.
