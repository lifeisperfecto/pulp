{ lib, buildGoModule }:
buildGoModule {
  pname = "pulpd";
  version = "0-unstable";
  src = lib.fileset.toSource {
    root = ../.;
    fileset = lib.fileset.unions [
      ../go.mod
      ../go.sum
      (lib.fileset.fileFilter (f: f.hasExt "go") ../.)
    ];
  };
  vendorHash = "sha256-3W92CX61I7YidlybukytuhqSUJtIbsq8MdEfJ+/Pb7s=";

  meta = {
    description = "OPDS server";
    homepage = "https://github.com/lifeisperfecto/pulp";
    mainProgram = "pulpd";
  };
}
