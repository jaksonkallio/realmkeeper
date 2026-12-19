using Realmkeeper.Events;
using Realmkeeper.Transport;
using Vintagestory.API.Common;
using Vintagestory.API.Server;

namespace Realmkeeper.Sessions;

/// <summary>
/// Keeps the realm to its schedule: players can only be in the world while a session runs. A
/// player who joins outside a session is turned away with when the next one starts; players
/// online are warned as a session nears its end, and sent away when it ends. Players with the
/// <see cref="AnytimePrivilege"/> (admins, by default) come and go as they like.
///
/// If the realm sets an ExileDuration, a player who dies is also sent away, and kept away until
/// that much session time has passed: only time the realm is open counts, so the end of a session
/// doesn't cut an exile short.
///
/// The schedule lives here, in the mod config, rather than in the stats backend, so the server
/// keeps to it whether or not the backend is reachable. It is reported to the backend at startup
/// and hourly as a realm_schedule event, so the site can show it.
/// </summary>
public sealed class SessionGate
{
    /// <summary>Lets a player join outside sessions, and spares them exile. Granted to admins automatically.</summary>
    public const string AnytimePrivilege = "joinanytime";

    /// <summary>How long a player who dies sees the death screen before being sent into exile.</summary>
    private const int ExileGraceMs = 5000;

    /// <summary>How often the gate checks whether a session has ended or is about to.</summary>
    private const int TickMs = 10_000;

    /// <summary>How far ahead the realm_schedule report lists sessions.</summary>
    private static readonly TimeSpan ReportAhead = TimeSpan.FromDays(42);
    private const int ReportMaxSessions = 200;
    private const int ReportIntervalMs = 60 * 60 * 1000;

    private readonly ICoreServerAPI _api;
    private readonly RealmConfig _config;
    private readonly EventSink _sink;
    private readonly bool _reportDisabled;
    private readonly ILogger _log;

    /// <summary>Null when the realm config is invalid: then nothing is enforced.</summary>
    private readonly RealmSchedule? _schedule;
    private readonly ExileStore _exiles;

    /// <summary>The end of the session the warnings below were given for.</summary>
    private DateTime? _warnedSessionEnd;
    private readonly HashSet<int> _warned = new();

    /// <summary>Players this gate sent away, so their player_leave can say why.</summary>
    private readonly Dictionary<string, string> _sentAway = new();

    public SessionGate(ICoreServerAPI api, RealmkeeperConfig config, EventSink sink, ILogger log)
    {
        _api = api;
        _config = config.Realm;
        _sink = sink;
        _log = log;
        _exiles = new ExileStore(api);
        _reportDisabled = config.DisabledEvents.Contains(EventTypes.RealmSchedule, StringComparer.OrdinalIgnoreCase);
        try
        {
            _schedule = RealmSchedule.FromConfig(_config);
        }
        catch (FormatException e)
        {
            _log.Error("Realm schedule in ModConfig/{0} is invalid, so it is NOT enforced: {1}", RealmkeeperConfig.FileName, e.Message);
        }
    }

    /// <summary>Loads the exiles from the world save. Call once the save is loaded.</summary>
    public void LoadSaveData() => _exiles.Load();

    /// <summary>Whether the schedule is valid and actually limits when players can join.</summary>
    public bool Enforced => _schedule is { IsUnrestricted: false };

    public void Register()
    {
        _api.Permissions.RegisterPrivilege(AnytimePrivilege, "Join the realm outside its scheduled sessions, and never be exiled");

        // Registered before EventHooks' handlers, so a refused player is gone before anything is recorded.
        _api.Event.PlayerJoin += p => Guard(() => OnPlayerJoin(p));
        _api.Event.PlayerDeath += (p, _) => Guard(() => OnPlayerDeath(p));
        _api.Event.ServerRunPhase(EnumServerRunPhase.RunGame, () => Guard(() =>
        {
            Report();
            if (_schedule != null) _log.Notification("Realm schedule: {0}", Describe(_schedule.StateAt(DateTime.UtcNow)));
        }));
        _api.Event.RegisterGameTickListener(_ => Guard(Tick), TickMs);
        _api.Event.RegisterGameTickListener(_ => Guard(Report), ReportIntervalMs);

        _api.ChatCommands.Create("realm")
            .WithDescription("When the realm is open: the next sessions and the schedule")
            .RequiresPrivilege(Privilege.chat)
            .HandleWith(_ => TextCommandResult.Success(StatusText()));
    }

    /// <summary>Whether this player may be in the world right now.</summary>
    public bool Admits(IServerPlayer player) => Refusal(player, DateTime.UtcNow) == null;

    /// <summary>Why the gate sent this player away ("session_end", "closed" or "exiled"), if it did; forgets it.</summary>
    public string? TakeSentAwayReason(string playerUid) => _sentAway.Remove(playerUid, out var reason) ? reason : null;

    /// <summary>Why this player may not be in the world now, and what to tell them; null if they may.</summary>
    private (string Reason, string Message)? Refusal(IServerPlayer player, DateTime now)
    {
        if (_schedule == null || player.HasPrivilege(AnytimePrivilege)) return null;
        // An exile ends during a session, so when it ends says more than when the realm next opens.
        if (InExile(player.PlayerUID, now, out var until)) return ("exiled", ExileMessage(until));
        var state = _schedule.StateAt(now);
        return state.IsOpen ? null : ("closed", ClosedMessage(state));
    }

    /// <summary>
    /// Whether the player is in exile now, and until when (null: until the realm ends). An exile
    /// found to be over is forgotten.
    /// </summary>
    private bool InExile(string playerUid, DateTime now, out DateTime? until)
    {
        until = null;
        if (_schedule?.Exile is not { } exile || _exiles.DiedAt(playerUid) is not { } diedAt) return false;
        until = _schedule.ExileEndsAt(diedAt, exile);
        if (until is { } end && end <= now)
        {
            _exiles.Release(playerUid);
            return false;
        }
        return true;
    }

    private void OnPlayerJoin(IServerPlayer player)
    {
        if (Refusal(player, DateTime.UtcNow) is { } refusal) SendAway(player, refusal.Reason, refusal.Message);
    }

    private void OnPlayerDeath(IServerPlayer player)
    {
        if (_schedule?.Exile is not { } exile || player.HasPrivilege(AnytimePrivilege)) return;
        var now = DateTime.UtcNow;
        _exiles.Exile(player.PlayerUID, now);
        var message = "You have perished. " + ExileMessage(_schedule.ExileEndsAt(now, exile));
        _log.Notification("{0} died and is exiled for {1} of session time", player.PlayerName, RealmSchedule.FormatDuration(exile));
        // A moment's grace, so they see their death before they're sent away.
        _api.Event.RegisterCallback(_ => Guard(() =>
        {
            if (_api.World.AllOnlinePlayers.Any(p => p.PlayerUID == player.PlayerUID)) SendAway(player, "exiled", message);
        }), ExileGraceMs);
    }

    /// <summary>What an exiled player is told.</summary>
    private string ExileMessage(DateTime? until) =>
        $"You are exiled for {RealmSchedule.FormatDuration(_schedule!.Exile!.Value)} of play. " +
        (until is { } end ? $"You may return {When(end)}." : "You may not return before the realm ends.");

    /// <summary>Ends a player's exile early, by their name. For /realmkeeper pardon.</summary>
    public string Pardon(string name)
    {
        var data = _api.PlayerData.GetPlayerDataByLastKnownName(name);
        if (data == null) return $"No player named {name} has been here.";
        return _exiles.Release(data.PlayerUID)
            ? $"{data.LastKnownPlayername} is pardoned and may return."
            : $"{data.LastKnownPlayername} isn't in exile.";
    }

    /// <summary>Who is in exile and until when. For /realmkeeper pardon with no name.</summary>
    public string ExilesText()
    {
        if (_schedule?.Exile is not { } exile) return "Exile is off (no ExileDuration in the realm config).";
        var now = DateTime.UtcNow;
        var lines = new List<string>();
        foreach (var uid in _exiles.All.Keys.ToList())
        {
            if (!InExile(uid, now, out var until)) continue;
            var name = _api.PlayerData.GetPlayerDataByUid(uid)?.LastKnownPlayername ?? uid;
            lines.Add($"  {name}: " + (until is { } end ? $"returns {When(end)}" : "until the realm ends"));
        }
        return lines.Count == 0
            ? $"No one is in exile. (Exile is {RealmSchedule.FormatDuration(exile)} of play.)"
            : $"In exile ({RealmSchedule.FormatDuration(exile)} of play each):\n" + string.Join("\n", lines);
    }

    private void Tick()
    {
        if (!Enforced) return;
        var now = DateTime.UtcNow;
        var state = _schedule!.StateAt(now);

        if (state.IsOpen)
        {
            if (state.ClosesAt is not { } closes) return;
            if (_warnedSessionEnd != closes)
            {
                _warnedSessionEnd = closes;
                _warned.Clear();
            }
            var left = closes - now;
            var due = _config.WarnMinutesBefore!.Where(m => left <= TimeSpan.FromMinutes(m) && _warned.Add(m)).ToList();
            if (due.Count > 0)
            {
                var minutes = Math.Max(1, (int)Math.Ceiling(left.TotalMinutes));
                _api.BroadcastMessageToAllGroups(
                    $"The session ends in {RealmSchedule.FormatDuration(TimeSpan.FromMinutes(minutes))}.",
                    EnumChatType.Notification);
            }
            return;
        }

        // Only players fully in the game. One still joining is in the world a moment before PlayerJoin
        // fires, and OnPlayerJoin turns them away as arriving at a closed realm, not as one whose
        // session ended. One let in just before the end is caught here once they're playing.
        foreach (var p in _api.World.AllOnlinePlayers)
        {
            if (p is IServerPlayer { ConnectionState: EnumClientState.Playing } sp && !sp.HasPrivilege(AnytimePrivilege))
            {
                SendAway(sp, "session_end", "The session has ended. " + ClosedMessage(state));
            }
        }
    }

    /// <summary>
    /// Disconnects a player, telling them why. Other players see a short reason in chat, e.g.
    /// "Player Alice got removed. Reason: exiled", not the message meant for the player.
    /// </summary>
    private void SendAway(IServerPlayer player, string reason, string message)
    {
        _sentAway[player.PlayerUID] = reason;
        _log.Notification("Sending {0} away ({1})", player.PlayerName, reason);
        var forOthers = reason switch
        {
            "exiled" => "exiled",
            "session_end" => "the session ended",
            _ => "the realm is closed",
        };
        try
        {
            Disconnect(player, message, forOthers);
        }
        catch (Exception e) when (e is MissingMemberException or TypeLoadException or InvalidCastException)
        {
            // The game's internals moved (see Disconnect). The player sees "unknown", but is still sent away.
            _log.Warning("Couldn't tell {0} why they were sent away: {1}", player.PlayerName, e.Message);
            player.Disconnect(forOthers);
        }
    }

    /// <summary>
    /// IServerPlayer.Disconnect(message) doesn't do what its docs say: the message goes only to the
    /// other players and the server log, and the player sent away sees "unknown" (as of 1.22.7).
    /// The server's own DisconnectPlayer takes a message for each, so it's called directly. It's
    /// the game's internals rather than its API, so it's kept apart: if a game update moves them,
    /// calling this throws, and SendAway falls back to the API.
    /// </summary>
    [System.Runtime.CompilerServices.MethodImpl(System.Runtime.CompilerServices.MethodImplOptions.NoInlining)]
    private void Disconnect(IServerPlayer player, string forPlayer, string forOthers)
    {
        var server = (Vintagestory.Server.ServerMain)_api.World;
        if (!server.Clients.TryGetValue(player.ClientId, out var client) || client == null) return; // already gone
        server.DisconnectPlayer(client, forOthers, forPlayer);
    }

    /// <summary>What a player is told when the realm is closed.</summary>
    private string ClosedMessage(RealmState state)
    {
        var s = _schedule!;
        var realm = s.Name == "" ? "The realm" : $"The realm of {s.Name}";
        return state.Phase switch
        {
            RealmPhase.Ended => $"{realm} has ended. Thank you for playing!",
            RealmPhase.NotStarted when state.NextOpensAt is { } next => $"{realm} opens {When(next)}.",
            _ when state.NextOpensAt is { } next => $"The realm is resting. The next session begins {When(next)}.",
            _ => "The realm is closed.",
        };
    }

    /// <summary>
    /// "on Tuesday, December 8 at 7:00 PM (America/Chicago), in 2 days 4 hours". Rounded up to the
    /// minute (an exile can end mid-minute), so someone who comes back at the time given is let in.
    /// </summary>
    private string When(DateTime utc)
    {
        const long minute = TimeSpan.TicksPerMinute;
        var at = new DateTime((utc.Ticks + minute - 1) / minute * minute, DateTimeKind.Utc);
        return $"on {_schedule!.FormatLocal(at)} ({_schedule.Zone.Id}), in {RealmSchedule.FormatDuration(RoundUpToMinute(at - DateTime.UtcNow))}";
    }

    private static TimeSpan RoundUpToMinute(TimeSpan t) => TimeSpan.FromMinutes(Math.Ceiling(Math.Max(0, t.TotalMinutes)));

    private string Describe(RealmState state) => state.Phase switch
    {
        RealmPhase.Open when state.ClosesAt is { } closes => $"open, until {_schedule!.FormatLocal(closes)}",
        RealmPhase.Open => "open",
        _ => ClosedMessage(state),
    };

    private string StatusText()
    {
        if (_schedule == null) return "The realm's schedule is misconfigured, so the realm is open. Ask an admin to check the server log.";
        var s = _schedule;
        var exile = s.Exile is { } e ? $"Those who die are exiled for {RealmSchedule.FormatDuration(e)} of play." : null;
        if (s.IsUnrestricted) return "The realm has no schedule: it's always open." + (exile == null ? "" : "\n" + exile);

        var now = DateTime.UtcNow;
        var state = s.StateAt(now);
        var lines = new List<string>();
        if (s.Name != "") lines.Add($"Realm: {s.Name}");
        lines.Add(state.IsOpen
            ? state.ClosesAt is { } closes ? $"The realm is open until {s.FormatLocal(closes)}, for {RealmSchedule.FormatDuration(RoundUpToMinute(closes - now))} more." : "The realm is open."
            : ClosedMessage(state));

        var upcoming = s.Windows(now, now + RealmSchedule.LookAhead).Where(w => w.Start > now).Take(5).ToList();
        if (upcoming.Count > 0)
        {
            lines.Add($"Next sessions ({s.Zone.Id}):");
            lines.AddRange(upcoming.Select(w => $"  {s.FormatLocal(w.Start)}, for {RealmSchedule.FormatDuration(w.End - w.Start)}"));
        }
        foreach (var sch in s.Schedules)
        {
            lines.Add($"Schedule: {sch.Describe()}, for {RealmSchedule.FormatDuration(sch.Duration)}");
        }
        if (exile != null) lines.Add(exile);
        return string.Join("\n", lines);
    }

    /// <summary>Tells the backend the realm's schedule and its coming sessions.</summary>
    private void Report()
    {
        if (_reportDisabled) return;
        var now = DateTime.UtcNow;
        var s = _schedule;
        var data = new Dictionary<string, object?>
        {
            ["realm"] = string.IsNullOrWhiteSpace(_config.Name) ? null : _config.Name.Trim(),
            ["enforced"] = Enforced,
        };
        if (s != null)
        {
            data["time_zone"] = s.Zone.Id;
            data["starts_at"] = s.Start;
            data["ends_at"] = s.End;
            data["schedules"] = s.Schedules.Select(x => new Dictionary<string, object?>
            {
                // Monday first, as in Describe.
                ["days_of_week"] = x.DaysOfWeek.OrderBy(d => ((int)d + 6) % 7).Select(d => d.ToString()[..3].ToUpperInvariant()).ToList(),
                ["days_of_month"] = x.DaysOfMonth.Order().ToList(),
                ["at"] = x.At.ToString("HH:mm", System.Globalization.CultureInfo.InvariantCulture),
                ["duration_minutes"] = (int)x.Duration.TotalMinutes,
                ["description"] = x.Describe(),
            }).ToList();
            data["sessions"] = s.Windows(now, now + ReportAhead).Take(ReportMaxSessions).Select(w => new Dictionary<string, object?>
            {
                // Open-ended bounds have no time to report.
                ["starts_at"] = w.Start == DateTime.MinValue ? null : w.Start,
                ["ends_at"] = w.End == DateTime.MaxValue ? null : w.End,
            }).ToList();
        }
        _sink.Enqueue(new GameEvent { Type = EventTypes.RealmSchedule, Data = data });
    }

    private void Guard(Action action)
    {
        try
        {
            action();
        }
        catch (Exception e)
        {
            _log.Error("Realm schedule: {0}", e);
        }
    }
}
