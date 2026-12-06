# My T Companion 1.10.68

Updates the MQTT WebSocket dependency to the upstream fix for GO-2026-6278. Existing connection and authentication settings are preserved.

Adds an optional, owner-authenticated `activity_observation` record to companion-status for compatible My T 8.11 clients. The recorded time, drive identity, odometer, speed, elevation, and cabin/outside temperatures come from one saved TeslaMate positions row for the selected vehicle. The read is bounded to two seconds and failures leave other status fields available.

This lets the client retain the last recorded environment reading while asleep and pair actual odometers from the same ongoing drive. Query time is not a sensor measurement time; missing values remain unknown, while genuine zero and negative temperatures/elevation are preserved. Existing battery observation behavior is unchanged.

No vehicle wake requests, Tesla commands, database migrations, telemetry writes, notification or pairing changes. Requires the compatible App update; server publication alone does not install that App. Update through the verified updater or the separately signed HostBox catalog, keeping the previous verified archive for rollback.

Only requests that opt in with `include=activity_observation` perform this read. Ordinary status and existing battery-recovery requests keep their previous behavior.
