# Guild SDKs: Unity and Godot

Both SDKs talk to the same Guild server and behave the same way: same limits, same offline queue, same experiment assignment (checked against `contracts/testvectors/`). This page shows them side by side.

| | Unity | Godot |
|---|---|---|
| Engine | Unity 2022.3 LTS or Unity 6 | Godot 4.3 or later (GDScript) |
| Package | `com.factoriato.guild` (UPM), namespace `Factoriato.Guild` | `addons/guild`, autoload `Guild` |
| Install | Package Manager › *Add package from git URL* › `https://github.com/factoriato/guild-unity.git#0.1.0` | Copy `addons/guild` into your project and enable **Guild** in Project Settings › Plugins |
| Settings | **Guild › Settings** creates `Assets/Guild/Resources/GuildSettings.asset` | Enabling the plugin creates `res://guild_settings.tres` |
| Async style | `await …Async()`, throws `GuildException` (`.Code`, `.Status`) | `await …`, returns `GuildResult` (`.ok`, `.value`, `.code`, `.message`) |
| Repository | [guild-unity](https://github.com/factoriato/guild-unity) | [guild-godot](https://github.com/factoriato/guild-godot) |
| Licence | MIT | MIT |

Settings hold the server endpoint, project ID, environment and the **public** keys (console › Deployment › API keys). Public keys only identify the game and environment. **Never put a server key (`sk_…`) in a game build.**

With settings present, both SDKs start on their own: they sign in anonymously (resuming the saved session), start a Lantern session and refresh Remote Config. Unity raises `Guild.Started`; Godot emits `Guild.started`.

## Squire

| | Unity | Godot |
|---|---|---|
| Anonymous sign-in | `await Guild.Squire.Auth.SignInAnonymouslyAsync()` | `await Guild.squire.auth.sign_in_anonymously()` |
| Device sign-in | `SignInWithDeviceAsync(deviceId)` | `sign_in_with_device(device_id)` |
| Link an ID | `LinkCustomIdAsync("steam:…")` | `link_custom_id("steam:…")` |
| Sign out | `SignOutAsync()` | `sign_out()` |
| Profile | `Guild.Squire.Profile.GetAsync()` / `SetAsync(displayName: …)` | `Guild.squire.profile.get_profile()` / `set_profile(display_name)` |
| Save | `Guild.Squire.Storage.SaveAsync("save.slot1", new { level = 3 })` | `Guild.squire.storage.save("save.slot1", {"level": 3})` |
| Load | `LoadAsync("save.slot1")` → `StoredValue` (`null` if missing) | `load("save.slot1")` → `value` is `null` if missing |
| Optimistic write | `SaveAsync(key, value, expectedVersion: 4)` | `save(key, value, 4)` |
| Delete | `DeleteAsync(key)` | `delete(key)` |
| Global data (read-only) | `LoadGlobalAsync(key)` | `load_global(key)` |
| Remote Config | `Guild.Squire.RemoteConfig.Get("cabin_chaos_level", 3)` | `Guild.squire.remote_config.get_value("cabin_chaos_level", 3)` |
| Refresh config | `RefreshAsync()` | `refresh()` |
| Submit score | `Guild.Squire.Leaderboards.SubmitAsync("distance", 1200)` | `Guild.squire.leaderboards.submit("distance", 1200)` |
| Top / around me | `GetTopAsync("distance", 10)` / `GetAroundAsync("distance", 5)` | `get_top("distance", 10)` / `get_around("distance", 5)` |
| Create lobby | `Guild.Squire.Coop.CreateLobbyAsync(4)` | `Guild.squire.coop.create_lobby(4)` |
| Join by code | `JoinByCodeAsync("K7QX2M")` | `join_by_code("K7QX2M")` |
| Start (host) | `StartAsync()` | `start()` |
| Leave / kick | `LeaveAsync()` / `KickAsync(playerId)` | `leave()` / `kick(player_id)` |
| Relay connection | `Guild.ConnectRelay()` → `RelayConnection` | `Guild.squire.coop.connect_relay()` → `GuildRelay` |
| Engine networking | `GuildRelayTransport` for Netcode for GameObjects (1.5+) | `GuildRelayPeer` (`MultiplayerPeerExtension`) |

Limits, enforced by the SDK before sending and again by the server:
- Storage keys use `a–z 0–9 _ . -`, up to 128 characters.
- A value can hold up to 256 KB.
- Each player has 1 MB in total.

Remote Config reads never wait: they return the cached value (kept across restarts) or your default.

Leaderboards and Co-op Sessions are off for each game until an Owner or Admin switches them on in the console.

### Co-op relay

- Relay payloads are limited to 1,200 bytes.
- The engine transports add reliable, ordered delivery with fragmentation for messages up to about 280 KB. The frames are the same in both SDKs, so a Unity host and a Godot client could share a session as long as their game messages match.
- When the host leaves, the relay promotes the lowest remaining slot. Neither Netcode for GameObjects nor Godot's high-level multiplayer migrates hosts on its own, so the SDKs tell the game (`HostChanged` / `host_changed`) and the game decides: re-host, or return to the lobby.

## Lantern

| | Unity | Godot |
|---|---|---|
| Track | `Guild.Lantern.Track("level_complete", new { level = 3 })` | `Guild.lantern.track("level_complete", {"level": 3})` |
| Send now | `await Guild.Lantern.FlushAsync()` | `await Guild.lantern.flush()` |
| Consent | `Guild.Lantern.SetConsent(true)` | `Guild.lantern.set_consent(true)` |
| Sessions | automatic; `StartSession()` / `EndSession()` | automatic; `start_session()` / `end_session()` |
| Crash reports | automatic (unhandled exceptions and errors); `ReportCrashAsync(…)` | automatic (script errors, Godot 4.5+); `report_crash(…)` |

Event limits, the same in both SDKs and on the server (`contracts/testvectors/limits.json`):
- Event and property names match `^[a-z][a-z0-9_]{0,63}$`.
- An event can have up to 50 properties.
- A property value can be up to 1 KB.
- A whole event can be up to 8 KB.

An event that breaks a limit is refused: `Track` returns `false` and the reason is logged. Nothing is truncated.

The offline queue:
- Holds up to 5,000 events or 2 MB. When full, the oldest custom events are dropped first; core events (install, session, purchase, crash, exposure) are kept.
- Survives restarts.
- Is sent in gzipped batches of 100 every 10 seconds and when the game pauses.
- After a failure, it waits before retrying: 1 second at first, doubling up to 5 minutes, with some randomness.

With **Require consent** on, nothing is queued until `SetConsent(true)`. Turning consent off drops everything still queued. Lantern never stores IP addresses.

## Crossroads

| | Unity | Godot |
|---|---|---|
| Variant | `Guild.Crossroads.GetVariant("cabin_chaos_v2")` (`null` if not in it) | `Guild.crossroads.get_variant("cabin_chaos_v2")` (`""` if not in it) |
| Config with experiments | `Guild.Crossroads.GetConfig("cabin_chaos_level", 3)` | `Guild.crossroads.get_config("cabin_chaos_level", 3)` |

Experiments arrive with Remote Config, and variants are assigned on the device with the server's function, so no network call is needed:
- The bucket is SHA-256 of `salt:player_id`.
- Audience rules apply: platform, version range and new players.

The first read of an experiment in a session sends one `experiment_exposure` event. Players held back from a rollout are reported as `control`.

## Testing

| | Command |
|---|---|
| Unity core (no Unity needed) | In guild-unity: `dotnet test Tests~/Core.Tests` |
| Godot addon | In guild-godot: `godot --headless --path . --import`, then `godot --headless --path . --script res://tests/run_tests.gd` |
| Godot against a server | The same test script with `GUILD_E2E_ENDPOINT` and `GUILD_E2E_KEY` set (a Development public key): it signs in, saves, reads config, sends events and, with `GUILD_E2E_EXPERIMENT`, gets a variant |
| Unity against a server | `dotnet test Tests~/Core.Tests --filter Category=E2E` with the same variables; `GUILD_E2E_RELAY=1` also connects two players through the relay |

Guild's CI runs all of these on every change, with the Godot tests on 4.3 and 4.8. It also runs a journey against the same Compose stack as the console tests. In that journey each SDK signs in a player, saves, reads config, gets a variant and sends events, and two players connect through the relay. The results are then checked through the console API.

What CI can't test: the Unity-only adapter (`Runtime/Unity`: UnityWebRequest transport, PlayerPrefs storage, lifecycle and crash capture) and the Netcode transport, because they need the Unity Editor. The sample (`Samples~/Sample`) covers them by hand, including a 2-player local co-op test.
