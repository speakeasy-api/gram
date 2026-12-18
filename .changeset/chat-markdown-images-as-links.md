---
"dashboard": patch
---

Chat messages in Speakeasy Elements and in the dashboard's chat logs no longer load images from markdown. A markdown image now shows as a link with its host, and the image opens only when the viewer clicks it. Before, a prompt-injected model reply could put chat data in an image URL and the viewer's browser sent it to that host as soon as the message rendered.
