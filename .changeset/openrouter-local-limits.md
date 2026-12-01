---
"server": patch
---

Inference through a federated OpenRouter identity now enforces each organization's monthly limit locally: once its metered usage of a key type this UTC month reaches the limit in its row, further requests fail with the same insufficient-credits error OpenRouter's 402 produces, until the month resets or the limit is raised. Usage is cached per process for 15 seconds, so requests can overshoot the limit by what is recorded in that window. Organizations still using their own key keep OpenRouter's enforcement.
