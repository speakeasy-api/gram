---
"server": minor
---

The server has a new public endpoint, `POST /rpc/external.receiveGitHubSecretScanningAlert` on the `external` service, for GitHub's secret scanning partner program. When GitHub finds one of our API keys in a public repository or package, it posts the match here. The server checks GitHub's signature, then revokes the key if it is still live and records the revocation in the organization's audit log. The audit entry's actor reads "Revoked automatically because the key was found in public".
