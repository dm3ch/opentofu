# Local modules are never locked.

module "local" {
  source = "./child"
}
