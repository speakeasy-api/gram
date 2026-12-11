---
"server": patch
"dashboard": patch
---

A project holds at most 100 triggers. Deleted triggers, wakes that fired or were cancelled, and the system-managed dashboard and Speakeasy Slack triggers do not count. Creating a trigger or a wake past the limit returns HTTP 400 naming the limit. Wakes cannot be paused or resumed; cancel a wake instead. Cron schedules must fire at least 5 minutes apart when a trigger is created or its schedule is changed; a trigger saved with a shorter schedule keeps running and stays editable while its schedule stays the same. Creating a project through the management API is metered per user (5 a minute) and per organization (50 a minute, shared with the Platform MCP `create_project` tool), and requests past either allowance receive HTTP 429. When the allowance cannot be checked, project creation returns HTTP 500.
