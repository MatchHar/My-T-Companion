# 1.10.75 — Short parking stops

Add `short_stops=1` to road-parking summary and detail requests to include brief stops. A recorded door opening is evidence of a stop, not proof of an occupant leaving. Nearby completed gaps of 60–299 seconds without that evidence are marked inferred. Older clients retain the five-minute filter. No new database permissions or schema changes.
