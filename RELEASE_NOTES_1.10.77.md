# 1.10.77 — TeslaMate 4.6 and charging cards

Authenticated car status accepts include=capacity_baseline to read usable_kwh_new for one enabled car (10–200 kWh). Missing or unsupported settings yield null. Older apps ignore this value. Charging cards respect per-device venue preferences on supporting clients. Legacy clients retain their switch. Tested installation progress across multiple MQTT updates. No schema, role or pairing changes.
