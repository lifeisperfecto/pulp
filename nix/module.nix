packages:
{
  config,
  lib,
  pkgs,
  ...
}:
let
  cfg = config.services.pulp;
  inherit (lib) mkOption types;
  settingsFormat = pkgs.formats.toml { };
  configFile = settingsFormat.generate "pulp.toml" cfg.settings;
in
{
  options.services.pulp = {
    enable = lib.mkEnableOption "Pulp OPDS server";

    package = lib.mkPackageOption packages.${pkgs.stdenv.hostPlatform.system} "pulpd" {
      pkgsText = "inputs.pulp.packages.${pkgs.stdenv.hostPlatform.system}";
    };

    user = mkOption {
      type = types.str;
      default = "pulp";
    };

    group = mkOption {
      type = types.str;
      default = "pulp";
      example = "media";
    };

    openFirewall = mkOption {
      type = types.bool;
      default = false;
    };

    settings = {
      host = mkOption {
        type = types.str;
        default = "127.0.0.1";
        example = "::1";
      };
      port = mkOption {
        type = types.port;
        default = 8001;
      };
      db_path = mkOption {
        type = types.path;
        default = "/var/lib/pulp/state/index.db";
      };
      library_path = mkOption {
        type = types.path;
        default = "/var/lib/pulp/library";
        example = "/srv/manga/library";
      };
      suwayomi_path = mkOption {
        type = types.str;
        default = "";
        example = "/srv/manga/downloads/mangas";
      };
      log_level = mkOption {
        type = types.enum [
          "DEBUG"
          "INFO"
          "WARN"
          "ERROR"
        ];
        default = "INFO";
      };
    };
  };

  config = lib.mkIf cfg.enable {
    users.groups = lib.mkIf (cfg.group == "pulp") { pulp = { }; };
    users.users = lib.mkIf (cfg.user == "pulp") {
      pulp = {
        isSystemUser = true;
        group = cfg.group;
      };
    };
    networking.firewall.allowedTCPPorts = lib.mkIf cfg.openFirewall [ cfg.settings.port ];
    # The default library sits outside the private state directory.
    systemd.tmpfiles.rules = lib.optional (
      cfg.settings.library_path == "/var/lib/pulp/library"
    ) "d /var/lib/pulp/library 2750 ${cfg.user} ${cfg.group} -";
    systemd.services.pulp = {
      description = "Pulp OPDS server";
      wantedBy = [ "multi-user.target" ];
      after = [
        "network.target"
      ]
      ++ lib.optional (cfg.settings.suwayomi_path != "") "suwayomi-server.service";
      serviceConfig = {
        User = cfg.user;
        Group = cfg.group;
        StateDirectory = "pulp/state";
        StateDirectoryMode = "0700";
        ExecStart = "${lib.getExe cfg.package} -config ${configFile}";
        Restart = "on-failure";
      };
    };
  };
}
