using Realmkeeper.Events;
using Realmkeeper.Factions;
using Realmkeeper.Sessions;
using Realmkeeper.Transport;
using Vintagestory.API.Common;
using Vintagestory.API.Server;

namespace Realmkeeper;

public class RealmkeeperModSystem : ModSystem
{
    private ICoreServerAPI? _api;
    private EventSink? _sink;

    public override bool ShouldLoad(EnumAppSide forSide) => forSide == EnumAppSide.Server;

    public override void StartServerSide(ICoreServerAPI api)
    {
        _api = api;
        var config = LoadConfig(api);

        _sink = new EventSink(config, Mod.Logger, Mod.Info.Version);
        var styles = new FactionStyleStore(api);
        // The gate registers first: its PlayerJoin handler must turn a player away before EventHooks records them.
        var gate = new SessionGate(api, config, _sink, Mod.Logger);
        var hooks = new EventHooks(api, config, _sink, styles, gate);
        api.Event.SaveGameLoaded += () =>
        {
            _sink.WorldId = api.WorldManager.SaveGame.SavegameIdentifier;
            styles.Load();
            gate.LoadSaveData();
        };

        gate.Register();
        hooks.Register();
        new FactionCommands(api, Heraldry.Load(), styles).Register();
        RegisterCommands(api, gate);

        _sink.Start();
        Mod.Logger.Notification("Event reporting started → {0}",
            _sink.DryRun ? "dry-run (set Endpoint in ModConfig/" + RealmkeeperConfig.FileName + " to send)" : config.Endpoint);
    }

    private RealmkeeperConfig LoadConfig(ICoreServerAPI api)
    {
        RealmkeeperConfig? config = null;
        try
        {
            config = api.LoadModConfig<RealmkeeperConfig>(RealmkeeperConfig.FileName);
        }
        catch (Exception e)
        {
            Mod.Logger.Error("Could not read ModConfig/{0}, using defaults: {1}", RealmkeeperConfig.FileName, e.Message);
        }

        config ??= new RealmkeeperConfig();
        config.Sanitize();
        // Write back so newly added options show up in the file with their defaults.
        api.StoreModConfig(config, RealmkeeperConfig.FileName);
        return config;
    }

    // Like /faction: with no arguments a command shows and changes nothing; with arguments it acts.
    private void RegisterCommands(ICoreServerAPI api, SessionGate gate)
    {
        TextCommandResult Status(TextCommandCallingArgs _) => TextCommandResult.Success(_sink?.Status() ?? "not running");
        api.ChatCommands.Create("realmkeeper")
            .WithDescription("Realmkeeper's reporting and exiles (admins)")
            .RequiresPrivilege(Privilege.controlserver)
            .HandleWith(Status)
            .BeginSubCommand("status")
                .WithDescription("Show event queue and delivery stats (the same as /realmkeeper)")
                .HandleWith(Status)
            .EndSubCommand()
            .BeginSubCommand("flush")
                .WithDescription("Send queued events now")
                .HandleWith(_ =>
                {
                    _sink?.RequestFlush();
                    return TextCommandResult.Success("Flush requested.");
                })
            .EndSubCommand()
            .BeginSubCommand("pardon")
                .WithDescription("List the players in exile and when they may return; end one's exile now with /realmkeeper pardon &lt;player&gt;")
                .WithArgs(api.ChatCommands.Parsers.OptionalWord("player"))
                .HandleWith(args => TextCommandResult.Success(
                    string.IsNullOrWhiteSpace(args[0] as string) ? gate.ExilesText() : gate.Pardon((string)args[0])))
            .EndSubCommand();
    }

    public override void Dispose()
    {
        // Runs on server shutdown, after the Shutdown run phase has queued server_stop.
        _sink?.Dispose();
        _sink = null;
        base.Dispose();
    }
}
