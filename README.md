# Pulp

A lightweight OPDS server for manga.

## FAQ

**Q: What features does it have?**

- OPDS API.
- Support for:
  - `.zip`, `.cbz`, `.rar`, and `.cbr` archives.
  - `.jpeg`, `.png`, `.webp`, `.tiff` and `.bmp` images.
- Nested folders in library.
- Lightweight memory footprint, optimised for a single user.

**Q: What's the OPDS support like?**

- The route for the OPDS catalog is `/opds/v1.2/series`
- This is the current [OPDS](https://specs.opds.io/) 1.2 feature support:
    - [x] Catalog feed.
    - [x] Downloading of archive files.
    - [x] Getting thumbnail of publications.
    - [x] Searching (via OpenSearch).
    - [x] Page streaming.

**Q: How do I start Pulp locally?**

From the repository root, run:

```console
> make build

> ./bin/pulpd -help
Usage of ./bin/pulpd:
  -config string
        path to the TOML configuration file
```

You may want to configure Pulp, you can do this via a TOML config:

```toml
host = "127.0.0.1"
port = 8001
db_path = "./index.db"
library_path = "./library"
suwayomi_path = ""
log_level = "INFO" # One of DEBUG, INFO, WARN, ERROR
```

**Q: How should I organise my manga?**

Give each series its own folder directly under `library_path`. Pulp uses
the folder name as the series title and scans its subfolders for archives.

```text
library/
├── Series A/
│   ├── Chapter 001.cbz
│   └── Chapter 002.cbz
└── Series B/
    └── Volume 01/
        └── Chapter 001.cbr
```

**Q: Suwayomi...? NixOS?**

Voilà!

```nix
{
  # Pulp needs read and write access to Suwayomi's
  # downloads to create hard links.
  users.groups.media = {};

  services.suwayomi-server = {
    enable = true;
    group = "media";
    settings.server = {
      downloadsPath = "/var/lib/pulp/downloads";

      # Download archives instead of loose images.
      downloadAsCbz = true;

      # Check for updates regardless of reading progress.
      excludeNotStarted = false;
      excludeUnreadChapters = false;

      # Download new chapters regardless of reading progress.
      autoDownloadNewChapters = true;
      excludeEntryWithUnreadChapters = false;
    };
  };

  # Allow newly downloaded chapters to be group-writable.
  systemd.services.suwayomi-server.serviceConfig.UMask = "0002";

  services.pulp = {
    enable = true;
    group = "media";
    settings = {
      db_path = "/var/lib/pulp/state/index.db";
      library_path = "/var/lib/pulp/library";

      # Suwayomi creates a mangas/ directory under downloadsPath.
      suwayomi_path = "/var/lib/pulp/downloads/mangas";
      log_level = "INFO";
    };
  };

  # Downloads and library must share a filesystem for hard links
  # to work. Pulp manages its own library and state directories.
  systemd.tmpfiles.rules = [
    # Allow both services to traverse the parent directory.
    "d /var/lib/pulp           0710 root     media -"
    # Inherit the media group for new files and directories.
    "d /var/lib/pulp/downloads 2775 suwayomi media -"
  ];
}
```
