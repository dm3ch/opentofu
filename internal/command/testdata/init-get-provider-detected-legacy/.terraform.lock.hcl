# The module is already installed under .terraform/modules, so with module
# dependency locking an entry must exist for it to be reused without a
# registry. Hashes are only verified when a package is freshly installed.
module "dicerolls" {
  source  = "registry.opentofu.org/acme/bar/random"
  version = "1.0.0"
  hashes  = ["h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="]
}
