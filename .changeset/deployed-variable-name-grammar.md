---
"server": patch
---

Deployments check variable names against `^[A-Za-z0-9_.-]{1,255}$`. A function manifest that declares a tool, auth input or resource variable outside that grammar fails the deployment, and the deployment logs name each offending variable. An OpenAPI security scheme whose key, or any variable name derived from it, is outside that grammar is skipped, and the deployment logs name it. Operations drop the security alternatives that need a skipped scheme; an operation whose every alternative needs one is skipped and logged. The rest of the document still deploys.
