# Companion 1.10.71

## Parking temperature timeline

- Adds an owner-authenticated, read-only history endpoint for cabin and outside
  temperature values already saved in TeslaMate `positions`.
- Reports the TeslaMate record timestamp as the observation time. TeslaMate does
  not expose a separate sensor measurement timestamp for these values.
- Keeps missing values and sleeping intervals as gaps; no interpolation,
  vehicle wake, new sampling, schema change, or separate retention is added.
- Adds capability and proxy-route detection so unsupported schemas and
  unavailable databases are not shown as empty history.

See [the API contract](docs/parking-temperature-history.md).
