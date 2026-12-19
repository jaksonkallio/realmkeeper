using System.Text;
using Vintagestory.API.Common;
using Vintagestory.API.Server;

namespace Realmkeeper.Factions;

/// <summary>
/// /faction: lets a faction's leader choose how it appears on the stats site. The game server
/// already knows who is speaking and who leads which group, so no web login is needed.
///
/// Every subcommand follows one rule, like the mod's other commands: with no arguments it shows
/// (the choices, or the current value) and changes nothing; with arguments it sets; and "none"
/// clears.
/// </summary>
public sealed class FactionCommands
{
    private readonly ICoreServerAPI _api;
    private readonly Heraldry _heraldry;
    private readonly FactionStyleStore _styles;

    public FactionCommands(ICoreServerAPI api, Heraldry heraldry, FactionStyleStore styles)
    {
        _api = api;
        _heraldry = heraldry;
        _styles = styles;
    }

    public void Register()
    {
        var p = _api.ChatCommands.Parsers;
        _api.ChatCommands.Create("faction")
            .WithDescription("Your factions' heraldry on the stats site; leaders choose its colours, crest and motto")
            .RequiresPrivilege(Privilege.chat)
            .RequiresPlayer()
            .HandleWith(Show)
            .BeginSubCommand("show")
                .WithDescription("Show your factions' heraldry (the same as /faction)")
                .HandleWith(Show)
            .EndSubCommand()
            .BeginSubCommand("colors")
                .WithAlias("colours")
                .WithDescription("List the colours; leaders set two with /faction colors &lt;primary&gt; &lt;secondary&gt;, or clear them with /faction colors none")
                .WithArgs(p.OptionalWord("primary"), p.OptionalWord("secondary"))
                .HandleWith(Colors)
            .EndSubCommand()
            .BeginSubCommand("crest")
                .WithDescription("List the crests; leaders set one with /faction crest &lt;name&gt;, or clear it with /faction crest none")
                .WithArgs(p.OptionalWord("crest"))
                .HandleWith(Crest)
            .EndSubCommand()
            .BeginSubCommand("motto")
                .WithDescription("Show the motto; leaders set it with /faction motto &lt;text&gt; (up to 80 characters), or clear it with /faction motto none")
                .WithArgs(p.OptionalAll("text"))
                .HandleWith(Motto)
            .EndSubCommand()
            .BeginSubCommand("choose")
                .WithDescription("If you lead several factions, show which one /faction changes, or pick one with /faction choose &lt;faction&gt;")
                .WithArgs(p.OptionalAll("faction"))
                .HandleWith(Choose)
            .EndSubCommand();
    }

    // ---- Handlers ---------------------------------------------------------------------------

    private TextCommandResult Colors(TextCommandCallingArgs args)
    {
        var primary = (args[0] as string)?.Trim().ToLowerInvariant();
        var secondary = (args[1] as string)?.Trim().ToLowerInvariant();
        if (string.IsNullOrEmpty(primary)) return TextCommandResult.Success(ListColors());

        if (!TryTarget(args, out var faction, out var error)) return error;
        if (IsClear(primary) && secondary == null)
        {
            _styles.Update(faction.GroupUid, s => { s.Primary = null; s.Secondary = null; });
            return TextCommandResult.Success($"{Name(faction)} has no colours now.");
        }
        if (secondary == null)
        {
            return TextCommandResult.Error("Name two colours, e.g. /faction colors gules or. /faction colors lists them.");
        }
        if (!_heraldry.TryGetColor(primary, out var p) || !_heraldry.TryGetColor(secondary, out var s2))
        {
            var bad = _heraldry.TryGetColor(primary, out _) ? secondary : primary;
            return TextCommandResult.Error($"\"{Vtml(bad)}\" isn't one of the colours. /faction colors lists them.");
        }
        _styles.Update(faction.GroupUid, s => { s.Primary = p.Name; s.Secondary = s2.Name; });
        return TextCommandResult.Success($"{Name(faction)} now flies {Swatch(p)} and {Swatch(s2)}.");
    }

    private TextCommandResult Crest(TextCommandCallingArgs args)
    {
        var name = (args[0] as string)?.Trim().ToLowerInvariant();
        if (string.IsNullOrEmpty(name)) return TextCommandResult.Success(ListCrests());

        if (!TryTarget(args, out var faction, out var error)) return error;
        if (IsClear(name))
        {
            _styles.Update(faction.GroupUid, s => s.Crest = null);
            return TextCommandResult.Success($"{Name(faction)} has no crest now.");
        }
        if (!_heraldry.TryGetCrest(name, out var crest))
        {
            return TextCommandResult.Error($"\"{Vtml(name)}\" isn't one of the crests. /faction crest lists them.");
        }
        _styles.Update(faction.GroupUid, s => s.Crest = crest.Name);
        return TextCommandResult.Success($"{Name(faction)} now bears the {crest.Label.ToLowerInvariant()}.");
    }

    private TextCommandResult Motto(TextCommandCallingArgs args)
    {
        var motto = Heraldry.CleanMotto(args[0] as string ?? "");
        if (motto.Length == 0) return ShowMottos(args);

        if (!TryTarget(args, out var faction, out var error)) return error;
        if (IsClear(motto))
        {
            _styles.Update(faction.GroupUid, s => s.Motto = null);
            return TextCommandResult.Success($"{Name(faction)} has no motto now.");
        }
        _styles.Update(faction.GroupUid, s => s.Motto = motto);
        return TextCommandResult.Success($"{Name(faction)}'s motto: \"{Vtml(motto)}\"");
    }

    /// <summary>/faction motto with no text: each of the caller's factions' mottos.</summary>
    private TextCommandResult ShowMottos(TextCommandCallingArgs args)
    {
        var groups = MemberGroups((IServerPlayer)args.Caller.Player);
        if (groups.Count == 0) return TextCommandResult.Success("You belong to no faction.");
        var lines = groups.Select(g =>
            _styles.Get(g.GroupUid)?.Motto is { } m ? $"{Name(g)}: \"{Vtml(m)}\"" : $"{Name(g)}: no motto yet");
        return TextCommandResult.Success(string.Join("\n", lines) +
            "\nLeaders: /faction motto &lt;text&gt; sets it, /faction motto none clears it.");
    }

    private TextCommandResult Choose(TextCommandCallingArgs args)
    {
        var player = (IServerPlayer)args.Caller.Player;
        var wanted = (args[0] as string)?.Trim() ?? "";
        var led = LedGroups(player);
        if (wanted.Length == 0) return ShowChoice(player, led);
        var match = led.FirstOrDefault(g => string.Equals(GroupName(g), wanted, StringComparison.OrdinalIgnoreCase));
        if (match == null)
        {
            return TextCommandResult.Error(led.Count == 0
                ? "You don't lead any faction."
                : $"You don't lead a faction called \"{Vtml(wanted)}\". You lead: {string.Join(", ", led.Select(g => Vtml(GroupName(g))))}.");
        }
        _styles.SetChosen(player.PlayerUID, match.GroupUid);
        return TextCommandResult.Success($"/faction now changes {Name(match)}.");
    }

    /// <summary>/faction choose with no name: which faction /faction changes, and the others led.</summary>
    private TextCommandResult ShowChoice(IServerPlayer player, List<PlayerGroupMembership> led)
    {
        switch (led.Count)
        {
            case 0: return TextCommandResult.Success("You don't lead any faction.");
            case 1: return TextCommandResult.Success($"You lead only {Name(led[0])}, so /faction changes it.");
        }
        var chosen = led.FirstOrDefault(g => g.GroupUid == _styles.GetChosen(player.PlayerUID));
        var all = string.Join(", ", led.Select(Name));
        return TextCommandResult.Success(chosen != null
            ? $"/faction changes {Name(chosen)}. You lead: {all}. Pick another with /faction choose &lt;faction&gt;."
            : $"You lead: {all}. Pick the one /faction changes with /faction choose &lt;faction&gt;.");
    }

    private TextCommandResult Show(TextCommandCallingArgs args)
    {
        var player = (IServerPlayer)args.Caller.Player;
        var groups = MemberGroups(player);
        if (groups.Count == 0)
        {
            return TextCommandResult.Success("You belong to no faction. Join or create a group to have one shown on the stats site.");
        }
        var sb = new StringBuilder();
        foreach (var g in groups)
        {
            var style = _styles.Get(g.GroupUid);
            sb.Append(Name(g));
            if (g.Level == EnumPlayerGroupMemberShip.Owner) sb.Append(" (you lead it)");
            sb.Append(": ");
            var parts = new List<string>();
            if (style?.Primary != null && _heraldry.TryGetColor(style.Primary, out var p1) && style.Secondary != null && _heraldry.TryGetColor(style.Secondary, out var p2))
                parts.Add($"{Swatch(p1)} and {Swatch(p2)}");
            if (style?.Crest != null && _heraldry.TryGetCrest(style.Crest, out var crest))
                parts.Add($"bearing the {crest.Label.ToLowerInvariant()}");
            if (style?.Motto != null)
                parts.Add($"\"{Vtml(style.Motto)}\"");
            sb.Append(parts.Count > 0 ? string.Join(", ", parts) : "no heraldry yet");
            sb.Append('\n');
        }
        sb.Append("/faction colors and /faction crest list the choices; leaders add one to set it, e.g. /faction crest swords.");
        return TextCommandResult.Success(sb.ToString());
    }

    // ---- Helpers ----------------------------------------------------------------------------

    /// <summary>
    /// The faction a command applies to: the one the caller leads, or for a leader of several,
    /// the one they picked with /faction choose.
    /// </summary>
    private bool TryTarget(TextCommandCallingArgs args, out PlayerGroupMembership faction, out TextCommandResult error)
    {
        var player = (IServerPlayer)args.Caller.Player;
        var led = LedGroups(player);
        faction = null!;
        error = null!;
        if (led.Count == 0)
        {
            error = TextCommandResult.Error("Only a faction's leader can change its heraldry, and you lead no group.");
            return false;
        }
        if (led.Count == 1)
        {
            faction = led[0];
            return true;
        }
        var chosen = _styles.GetChosen(player.PlayerUID);
        var pick = led.FirstOrDefault(g => g.GroupUid == chosen);
        if (pick == null)
        {
            error = TextCommandResult.Error($"You lead several factions ({string.Join(", ", led.Select(g => Vtml(GroupName(g))))}). Pick one first with /faction choose &lt;name&gt;.");
            return false;
        }
        faction = pick;
        return true;
    }

    /// <summary>
    /// The word that clears a value: "none" (documented), or "reset", which /faction colors took
    /// before, so players who learned it aren't surprised.
    /// </summary>
    private static bool IsClear(string value) =>
        value.Trim().ToLowerInvariant() is "none" or "reset";

    private static List<PlayerGroupMembership> MemberGroups(IServerPlayer player) =>
        (player.Groups ?? Array.Empty<PlayerGroupMembership>())
            .Where(g => g != null && g.Level != EnumPlayerGroupMemberShip.None)
            .ToList();

    private static List<PlayerGroupMembership> LedGroups(IServerPlayer player) =>
        (player.Groups ?? Array.Empty<PlayerGroupMembership>())
            .Where(g => g != null && g.Level == EnumPlayerGroupMemberShip.Owner)
            .ToList();

    private string GroupName(PlayerGroupMembership m) =>
        _api.Groups.PlayerGroupsById.TryGetValue(m.GroupUid, out var g) && g != null ? g.Name : m.GroupName;

    private string Name(PlayerGroupMembership m) => $"<strong>{Vtml(GroupName(m))}</strong>";

    /// <summary>
    /// Escapes text for a chat reply. Replies are VTML (Vintage Story's HTML-like chat markup), and
    /// the client drops a whole message it can't parse, so a stray &lt;name&gt; in usage text or in a
    /// player-chosen group name would make the reply silently vanish.
    /// </summary>
    private static string Vtml(string text) => text.Replace("&", "&amp;").Replace("<", "&lt;").Replace(">", "&gt;");

    private static string Swatch(Heraldry.ColorDef c) => $"<font color=\"{c.Hex}\">■ {c.Label.ToLowerInvariant()}</font>";

    private string ListColors()
    {
        var sb = new StringBuilder("Faction colours (leaders choose two with /faction colors &lt;primary&gt; &lt;secondary&gt;, or clear them with /faction colors none):\n");
        foreach (var family in _heraldry.Colors.GroupBy(c => c.Group))
        {
            sb.Append(family.Key).Append(": ");
            sb.Append(string.Join("  ", family.Select(c => $"<font color=\"{c.Hex}\">■ {c.Name}</font>")));
            sb.Append('\n');
        }
        return sb.ToString().TrimEnd();
    }

    private string ListCrests() =>
        "Faction crests (leaders choose one with /faction crest &lt;name&gt;, or clear it with /faction crest none):\n" +
        string.Join(", ", _heraldry.Crests.Select(c => $"{c.Name} ({c.Label.ToLowerInvariant()})"));
}
