# Changelog

Notable changes of the OpenVidu fork of `livekit-server`, which is versioned in lockstep with
OpenVidu. The changes of the upstream project are listed in `CHANGELOG.md`.

## [Unreleased]

### Added

- **Egress media stays in the private network**: participants of kind `EGRESS` get only the private IP of the node as ICE candidate and no STUN or TURN server, and their candidates with a public address are ignored, so the media Egress records no longer leaves through the public IP of the node to come back (in a cloud, through the Internet gateway, billed as data transfer). The private IP is the local side of the `rtc.use_external_ip` mapping; a node without that mapping keeps the previous behaviour. An Egress whose `ws_url` is a public IP, or a name that resolves to one, is taken to run outside the private network and keeps the candidates of any other participant. `openvidu.egress_public_candidates: true` gives those candidates to every Egress.

### Changed

- **Forwarded packets carry the MID header extension in single peer connection mode**: the packets the server forwards to a participant that joined with a single peer connection now carry the MID header extension (`sdes:mid`, RFC 8843), as browsers do, so the receiver knows the m-section of each packet before the answer that signals its SSRC is applied. Participants with two peer connections are not affected.
- **Internal services of OpenVidu products are left out of analytics**: a hidden `AGENT` participant with the attribute `openvidu.internal`, and a room created with that key in its metadata, are not written, nor is anything about them.

### Fixed

- **Every subscription plays in single peer connection mode**: when a client's offer was on its way, the server asked it again for the media sections it had already asked for, and the client added them twice. The server answered such a spare section `sendonly` with no track, and did the same with every section it had nothing to send on yet, such as the ones livekit-client offers before any subscription. The next subscription of that kind went onto one of those sections, and some clients never played it: the React Native SDK, and other clients built on libwebrtc 150.7871.04 or older, got no track for it, and Firefox, on Android too, let the receiver of that section take the packets of another subscription, whose video then never played. The server now asks once for each section, asks again only when two offers come without it, and answers `inactive` the sections it has nothing to send on. Participants with two peer connections are not affected.

## [3.10.0]

### Added

- **New analytics data model**: each node writes rooms, participants, tracks, subscriptions, egress, ingress, raw events, statistics and 5-minute, hourly and daily rollups to MongoDB in idempotent batches every `openvidu.analytics.interval`, with a retention per data class and a node heartbeat that also records a graceful stop. Collections, validators and indexes are created or updated at startup. Participant counts, minutes, unique identities and client breakdowns count standard participants only; egress, ingress, agent and SIP sessions are counted apart, by kind, and egress and ingress in the global rollups only. Credentials (TURN passwords, storage keys, stream keys, tokens in URLs) are never stored, and room and participant metadata only with `store_metadata`. A room records its topology, from the most participants and the most media senders connected at once, and whether it was recorded; both are counted in the hourly and daily rollups when it ends. New `openvidu.analytics` options: `retention` (per data class: `events`, `stats`, `tracks`, `entities`, `rollups_5min`, `rollups_hourly` and the optional `rollups_daily`), `stats_detail`, `anonymize_ip`, `store_metadata`, `events.store_types`, `queue` and `validation_action`; new metrics `openvidu_analytics_*`.
- **Analytics durations accept days**: `7d`, `400d` or `1d12h` besides Go durations, and the effective configuration is logged in that syntax. The server refuses to start on a retention above the MongoDB TTL limit (2^31−1 seconds), an entity retention under 2 days or a daily rollup retention shorter than the hourly one, naming the key.
- **Dropped analytics entries are logged**: a full queue logs a warning with the number of entries it dropped, at most once per queue and `openvidu.analytics.interval`.
- **API calls are analytics events**: every Twirp API response emits an `API_CALL` event, counted per method in the rollups.
- **Analytics node documents describe each server**: the RTC engine, the IP of the machine named by the media node label, when LiveKit started draining the server, and the rooms each server hosted and those the reconciler closed after it stopped reporting. Node documents expire with the `entities` retention.
- **Rollups record media statistics coverage**: every 5-minute, hourly and daily rollup document records whether the servers that wrote it report media statistics (`mediaStats.reported`, `mediaStats.missing`); a reconciler closure records the mark of the closed room or session.
- **Legacy analytics data is migrated automatically**: the first start migrates the `events` and `stats` of previous versions to the new data model in the background, on one node at a time, throttled and resumable, while live events are written as usual; the close events of the legacy fixer become reconciler closures. Progress is recorded in `schema_meta` (`_id: migration`), logged and exposed as `openvidu_analytics_migration_*` metrics; new options `openvidu.analytics.migration.enabled`, `rate` and `batch_size`.
- **Analytics reconciler**: rooms, participants (with their tracks and subscriptions), egress and ingress sessions whose end event never arrived are closed: the participants of a crashed node within about 2 minutes, its rooms with their last session once the dead node cleanup removed them from Redis (at the latest two `openvidu.cleanup_interval` after their last stats or event), and its egress and ingress sessions when LiveKit has not ended them two cleanup intervals after their room. Closed documents get an end time estimated from their last stats or event, `closedBy: reconciler` and the reason `RECONCILED`; an entity that still receives stats is never closed. One node at a time runs it every `openvidu.analytics.reconciler.interval`; new options `openvidu.analytics.reconciler.enabled`, `interval` and `max_closures_per_run`, and metrics `openvidu_analytics_reconciler_*`.
- **Analytics aggregator**: one node at a time samples every minute the rooms, participants, egress and ingress sessions active at once into the rollups, and computes the daily unique identities whatever `openvidu.analytics.reconciler.enabled`; metrics `openvidu_analytics_aggregator_*`.
- **Agents keep the attributes that name them**: whatever `openvidu.analytics.store_metadata` says, participants of kind `AGENT` keep the attributes `lk.agent_name` (the agent name of their worker) and `openvidu.agent` and `openvidu.agent.*` (the mark OpenVidu agents set), so OpenVidu Dashboard can name agents and tell OpenVidu agents apart.

### Changed

- **Synced with LiveKit v1.13.11** (from v1.13.7); the upstream changes are listed in `CHANGELOG.md`. The dynacast re-send after publisher answers (livekit/livekit#4907) and the disconnected participants reported on reconnect (livekit/livekit#4910, #4911), carried ahead of their release since 3.9.0, are now upstream's.
- **TURN relays reach the same media ports as LiveKit's own relay policy**: the embedded TURN relay only forwarded to peer ports inside `rtc.port_range_start`–`rtc.port_range_end`, and dropped every relayed packet when no range was configured. It now uses the media ports of LiveKit's relay policy (livekit/livekit#4992), still for every peer, cluster nodes included: the ICE port range, else `rtc.udp_port` (plus 3478 with `rtc.use_stun_port_as_ice`), and none with `rtc.force_tcp`. Packets to any other port are dropped silently, as LiveKit does, instead of failing with an error. Relay peers are still limited to this machine and the registered cluster nodes, which LiveKit does not do. TURN TCP relays (RFC 6062) can still be enabled with `turn.enable_rfc6062` (off by default), although LiveKit now refuses them unconditionally.
- **More peer addresses count as restricted when `turn.allow_restricted_peer_cidrs` is set**: besides private, loopback, link-local, multicast and unspecified addresses, `0.0.0.0/8`, carrier-grade NAT (`100.64.0.0/10`), `198.18.0.0/15`, `240.0.0.0/4` and the NAT64 prefixes (`64:ff9b::/96`, `64:ff9b:1::/48`) are now relayed to only when listed, the definition of LiveKit's relay policy (livekit/livekit#4992). This applies to cluster nodes and local addresses too: nodes that reach each other over such addresses, for example through Tailscale, need their range in the list. Without an allow list nothing changes.
- **Analytics requires MongoDB**: on a database without updates with an aggregation pipeline, such as Amazon DocumentDB, the server starts with analytics disabled and logs why; the analytics data and the dashboard need MongoDB.
- **Client IP addresses are no longer stored by default**: `openvidu.analytics.anonymize_ip` defaults to `true`; set it to `false` to store them.
- **Analytics data survives a graceful shutdown**: queued events and statistics are written, for at most 5 s, before the process exits.
- **The analytics `events` collection of previous versions is renamed to `legacy_events`** at the first start; after the migration, which drops `active_entities` and `last_alive`, it and the legacy `stats` are kept for a rollback until their last document expires (`legacyRetainedUntil`) and then dropped, which frees their disk space.

### Deprecated

- `openvidu.analytics.expiration`: mapped to `retention.events` and `retention.stats`, which replace it.
- `openvidu.analytics.fixer_interval`: mapped to `openvidu.analytics.reconciler.interval`, which replaces it.

### Removed

- **Legacy analytics writer**: the `stats`, `active_entities` and `last_alive` collections, the legacy `events` document shape, the active-entities fixer (replaced by the analytics reconciler) and the Redis analytics sink.

### Fixed

- **A backup codec has the layers of its own encodings**: livekit-client announces a codec added to a published track (a backup codec, such as VP8 behind AV1) with the layers of its encodings outside the codec, and without their sizes, so the server kept the layers of the track's first codec for it: a VP8 backup of a 1080p AV1 track was recorded at 233/700/2100 kbps instead of its own 160/450/3000 kbps. The codec now takes those layers, keeping the size the server already has for each quality that comes without one.
- **Shared screens stay sharp when their window is resized**: the layer sent to each viewer was chosen from the sizes the sharer announced when it started, so a viewer kept the small layer, upscaled and blurry, after the shared window shrank. The server now takes the sizes from the video it receives and updates them when they change. It applies to screen shares published with VP8 or H.264; other codecs keep the announced sizes.
- **Live nodes are no longer removed right after Redis comes back**: after a Redis outage or stall every node's stats are stale, and a dead node cleanup that ran before the other nodes had refreshed them removed live nodes and deleted their Rooms. A node now removes stale nodes only once its own entry in Redis has been refreshed on time for three stats intervals; the cleanup at startup, before the node has registered, leaves them to the cleanup `AvailableSeconds` later.
- **Idle TURN connections no longer pile up**: a client that reached the TURN server and then went silent — even with just a STUN Binding — held the connection, and any allocation behind it, open indefinitely. A TURN TCP connection idle in both directions is now closed after `turn.tcp_connection_idle_timeout_seconds` (default 60s; `<= 0` disables it); an active relay is never cut.
- **A stop signal during startup is no longer lost**: a `SIGTERM` or `SIGINT` received while the server was starting was ignored, and the process ran until a second signal or a kill; the server now stops as soon as it has started.
- **A recording stopped during a brief Redis stall is no longer reported as failed**: when no egress handler answered the stop request within about 3 s, the egress was marked `EGRESS_FAILED` ("egress lost") at once, even when its handler was alive and the request had only been delayed. The server now sends the stop request once more, and reads the egress again, before marking it lost: only a stall longer than about 6 s still does.
- **An analytics bug no longer stops the server**: in 3.9.0 a subscription whose final statistics had a NaN packet loss made the analytics writer panic, and the server exited. The new writer stores such values, and a panic anywhere in analytics is now logged with its stack and only drops the batch being written, ends the reconciler or aggregator run, or fails the legacy migration, which the next start retries.
- **Auto Participant Egress no longer records a participant twice after a full reconnection**: the reconnected client got a second recording while the first one went on. Now the first one goes on alone; a participant who leaves and joins again still gets a new one.

## [3.9.0]

### Fixed

- **Media nodes tolerate a slow Redis**: they are no longer declared dead when Redis answers late. (OpenVidu/openvidu-livekit#13)
- **Egress and ingress listings no longer block Redis**: the hashes are scanned in chunks instead of read in one go. (OpenVidu/openvidu-livekit#13, OpenVidu/openvidu-livekit#14)
- **TURN-only clients keep getting relays after a network change**: the default per-participant TURN allocation quota rises from 12 to 32.
- **Paused simulcast layers stay paused after a renegotiation**: every SDP answer made the publisher resume the layers that dynacast had paused, and they stayed on. With a single PeerConnection this happened on every subscription change. The server now sends the paused state again after each burst of answers. (livekit/livekit#4907)
- **Participants that left no longer linger after a reconnect**: a client that resumed its session could keep in its list participants that had disconnected just before its connection dropped. On reconnect the server now reports the participants that disconnected since 3 s before the last signal message it got from the client, instead of only since that message. (livekit/livekit#4910)
