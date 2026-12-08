---
"server": patch
"dashboard": patch
---

The connect page no longer leaves a stopped sign-in looking connected. When loading a server's tools fails because a sign-in the page still shows as connected can no longer be used, the page updates that service's card in place to show what happened, such as "Unavailable · try again shortly" or "Expired — reconnect to continue". The tools panel then says "The sign-in for <Service> stopped working. Its card above says what to do." and does not offer to give access to all tools. Your other choices on the page stay as they were. If the card can't be updated safely, the panel asks you to reload the page instead. On a gateway's server list, the Reconnect button and Manage link now follow what that page load found, so the first load and a reload show the same action.
