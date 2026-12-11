# My T Companion 1.10.70

- Add a durable, per-car software-update observation history for availability, download, installation and confirmed installed firmware. Progress uses its own live MQTT receipt clock; retained values and reconnects cannot invent event times.
- Expose additive software_observation status for My T. Download/install percentages remain reported observations; 100% alone never proves installation completed.
- Preserve existing multi-phone notification preferences, pairing, routing and data storage. Missing historical milestones remain unknown. No Tesla wake or vehicle command is added.

Validation: complete Go tests/race/vet and release boundary checks; CI additionally runs isolated PostgreSQL fixtures, dependency scanning, installer/rollback and release-archive checks. Upgrade keeps the existing data volume; roll back with the verified updater backup if health fails.

- Update Go to 1.26.12 and golang.org/x/net to v0.64.0 for the network-processing security fixes detected by the release scan.
