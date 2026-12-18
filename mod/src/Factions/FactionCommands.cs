using System.Text;
using Vintagestory.API.Common;
using Vintagestory.API.Server;

namespace Realmkeeper.Factions;

/// <summary>
/// /faction: lets a faction's leader choose how it appears on the stats site. The game server
/// already knows who is speaking and who leads which group, so no web login is needed.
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
            .WithDescription("Choose your faction's colours, crest and motto on the stats site (faction leaders only)")
            .RequiresPrivilege(Privilege.chat)
            .RequiresPlayer()
            .HandleWith(Show)
            .BeginSubCommand("show")
                .WithDescription("Show your faction's current heraldry")
                .HandleWith(Show)
            .EndSubCommand()
            .BeginSubCommand("palette")
                .WithDescription("List the colours you can choose")
                .HandleWith(_ => TextCommandResult.Success(ListColors()))
            .EndSubCommand()
            .BeginSubCommand("crests")
                .WithDescription("List the crests you can choose")
                .HandleWith(_ => TextCommandResult.Success(ListCrests()))
            .EndSubCommand()
            .BeginSubCommand("colors")
                .WithAlias("colours")
                .WithDescription("Set your faction's colours: /faction colors &lt;primary&gt; &lt;secondary&gt;, or /faction colors reset")
                .WithArgs(p.Word("primary"), p.OptionalWord("secondary"))
                .HandleWith(SetColors)
            .EndSubCommand()
            .BeginSubCommand("crest")
                .WithDescription("Set your faction's crest: /faction crest &lt;name&gt;, or /faction crest none")
                .WithArgs(p.Word("crest"))
                .HandleWith(SetCrest)
            .EndSubCommand()
            .BeginSubCommand("motto")
                .WithDescription("Set your faction's motto (up to 80 characters); with no text, clear it")
                .WithArgs(p.OptionalAll("text"))
                .HandleWith(SetMotto)
            .EndSubCommand()
            .BeginSubCommand("choose")
                .WithDescription("If you lead several factions, choose which one /faction changes")
                .WithArgs(p.All("faction"))
                .HandleWith(Choose)
            .EndSubCommand();
    }

    // ---- Handlers ---------------------------------------------------------------------------

    private TextCommandResult SetColors(TextCommandCallingArgs args)
    {
        if (!TryTarget(args, out var faction, out var error)) return error;
        var primary = ((string)args[0]).Trim().ToLowerInvariant();
        var secondary = (args[1] as string)?.Trim().ToLowerInvariant();

        if (primary is "reset" or "none" && secondary == null)
        {
            _styles.Update(faction.GroupUid, s => { s.Primary = null; s.Secondary = null; });
            return TextCommandResult.Success($"{Name(faction)} has no colours now.");
        }
        if (secondary == null)
        {
            return TextCommandResult.Error("Name two colours, e.g. /faction colors gules or. See /faction palette.");
        }
        if (!_heraldry.TryGetColor(primary, out var p) || !_heraldry.TryGetColor(secondary, out var s2))
        {
            var bad = _heraldry.TryGetColor(primary, out _) ? secondary : primary;
            return TextCommandResult.Error($"\"{Vtml(bad)}\" isn't one of the colours. See /faction palette.");
        }
        _styles.Update(faction.GroupUid, s => { s.Primary = p.Name; s.Secondary = s2.Name; });
        return TextCommandResult.Success($"{Name(faction)} now flies {Swatch(p)} and {Swatch(s2)}.");
    }

    private TextCommandResult SetCrest(TextCommandCallingArgs args)
    {
        if (!TryTarget(args, out var faction, out var error)) return error;
        var name = ((string)args[0]).Trim().ToLowerInvariant();
        if (name is "none" or "reset")
        {
            _styles.Update(faction.GroupUid, s => s.Crest = null);
            return TextCommandResult.Success($"{Name(faction)} has no crest now.");
        }
        if (!_heraldry.TryGetCrest(name, out var crest))
        {
            return TextCommandResult.Error($"\"{Vtml(name)}\" isn't one of the crests. See /faction crests.");
        }
        _styles.Update(faction.GroupUid, s => s.Crest = crest.Name);
        return TextCommandResult.Success($"{Name(faction)} now bears the {crest.Label.ToLowerInvariant()}.");
    }

    private TextCommandResult SetMotto(TextCommandCallingArgs args)
    {
        if (!TryTarget(args, out var faction, out var error)) return error;
        var motto = Heraldry.CleanMotto(args[0] as string ?? "");
        if (motto.Length == 0)
        {
            _styles.Update(faction.GroupUid, s => s.Motto = null);
            return TextCommandResult.Success($"{Name(faction)} has no motto now.");
        }
        _styles.Update(faction.GroupUid, s => s.Motto = motto);
        return TextCommandResult.Success($"{Name(faction)}'s motto: \"{Vtml(motto)}\"");
    }

    private TextCommandResult Choose(TextCommandCallingArgs args)
    {
        var player = (IServerPlayer)args.Caller.Player;
        var wanted = ((string)args[0]).Trim();
        var led = LedGroups(player);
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

    private TextCommandResult Show(TextCommandCallingArgs args)
    {
        var player = (IServerPlayer)args.Caller.Player;
        var groups = (player.Groups ?? Array.Empty<PlayerGroupMembership>()).Where(g => g.Level != EnumPlayerGroupMemberShip.None).ToList();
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
        sb.Append("Leaders: /faction colors, /faction crest, /faction motto. See /faction palette and /faction crests.");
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
        var sb = new StringBuilder("Faction colours (choose two with /faction colors &lt;primary&gt; &lt;secondary&gt;):\n");
        foreach (var family in _heraldry.Colors.GroupBy(c => c.Group))
        {
            sb.Append(family.Key).Append(": ");
            sb.Append(string.Join("  ", family.Select(c => $"<font color=\"{c.Hex}\">■ {c.Name}</font>")));
            sb.Append('\n');
        }
        return sb.ToString().TrimEnd();
    }

    private string ListCrests() =>
        "Faction crests (choose with /faction crest &lt;name&gt;):\n" +
        string.Join(", ", _heraldry.Crests.Select(c => $"{c.Name} ({c.Label.ToLowerInvariant()})"));
}
