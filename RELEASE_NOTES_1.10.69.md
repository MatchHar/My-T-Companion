# My T Companion 1.10.69

Keeps each phone’s push subscription independent. Legacy replace requests now join safely; pairing, pausing, capacity limits and restarts never silently discard another active or paused phone. Unpairing requires an explicit installation identifier. Pending-delivery counts describe the requesting installation.

Adds an owner-authenticated device list with names, last confirmation, enabled categories and a revision. Removing an old phone is a separate named confirmation that rejects stale revisions and removes only that phone’s subscription, queued messages and Live Activity sessions. Failed removal restores the registry. Responses expose no relay credentials or Apple account identifiers.

Charging and navigation Live Activity preferences remain separate. Compatible My T clients provide independent controls and device management; older clients retain their wire format with safer pairing behavior. Existing pairings and configuration are retained. Use the verified updater or signed HostBox catalog, keeping the previous verified archive for rollback. No Tesla commands, vehicle wake requests or database migration are introduced.
