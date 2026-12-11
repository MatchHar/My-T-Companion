# Parking temperature history API

`GET /api/v1/cars/{id}/parking-temperature-history` is the legacy read-only
alias for the owner-authenticated
`GET /api/companion/v1/cars/{id}/parking-temperature-history` route.
It reads only existing TeslaMate `positions` rows for the requested car. It
does not contact Tesla, wake the vehicle, sample new readings, store a second
copy, or change the TeslaMate schema.

## Time and missing data

`recorded_at` is the TeslaMate position row's database record time. TeslaMate
does not provide an independent sensor-measurement timestamp for these values;
the API explicitly reports `sensor_measurement_timestamps_available: false`.
Values are degrees Celsius. `inside_temp` and `outside_temp` remain nullable;
zero and negative values are valid readings, while absent values remain null.
The API omits rows that contain neither temperature. It does not fill gaps,
interpolate, or carry the last reading through a sleeping interval. A time with
no saved row is not evidence that the temperature was constant.

Retention is exactly the TeslaMate database's retention. Each request covers a
positive interval no longer than 31 days, with `from` inclusive and `to`
exclusive, both RFC3339 timestamps. Results are ordered newest first by
`(recorded_at, position_id)`. `limit` is optional (default 1000; maximum 2000).
When `has_more` is true, pass `next_cursor` with the same car and time interval.
The cursor is process-local; after a Companion restart, restart that interval's
history request from the first page.

## Response and errors

The `data.points` array contains `position_id`, `car_id`, `recorded_at`,
`inside_temp` and `outside_temp`. Page metadata includes `returned_count`,
`has_more` and `next_cursor`. The envelope's `meta` identifies the TeslaMate
source, Celsius unit, record-time policy and retention behavior. Coordinates
are not returned.

`/api/v1/capabilities` includes `parking_temperature_history_v1` only after a
bounded read-only schema check confirms the needed `positions` columns. A
missing relation or column is reported as unsupported (HTTP 501 on the history
route); database timeout/permission/connection failures are unavailable (HTTP
503), never an empty successful history. Unknown car IDs return HTTP 404; an
existing car with no saved temperatures returns a valid empty page.

Custom proxies must forward
`/api/v1/cars/{id}/parking-temperature-history` to Companion on `127.0.0.1:8083`
while retaining the existing TeslaMate owner authentication. The supplied
Caddy/Nginx snippets and installer include this route. The canonical
`/api/companion/v1/` path uses the existing Companion owner proxy.
