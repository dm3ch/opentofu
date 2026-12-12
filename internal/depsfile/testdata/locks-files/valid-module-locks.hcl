module "version-only" {
  source  = "registry.opentofu.org/example/one/aws"
  version = "1.0.0"
}

module "nested.call" {
  source      = "registry.opentofu.org/example/two/aws//modules/sub"
  constraints = "~> 2.0"
  version     = "2.0.3"
  hashes = [
    "test:placeholder-hash-2",
    "test:placeholder-hash-1",
  ]
}

provider "terraform.io/test/with-module-locks" {
  version = "1.0.0"
}
