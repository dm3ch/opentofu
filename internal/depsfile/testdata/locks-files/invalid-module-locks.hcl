module "duplicate" {
  source  = "registry.opentofu.org/example/one/aws"
  version = "1.0.0"
}

module "duplicate" { # ERROR: Duplicate module lock
  source  = "registry.opentofu.org/example/one/aws"
  version = "1.0.0"
}

module "bad-hash" {
  source  = "registry.opentofu.org/example/two/aws"
  version = "1.0.0"
  hashes  = ["nonsense"] # ERROR: Invalid module hash string
}

module "no-version" { # ERROR: Missing required argument
  source = "registry.opentofu.org/example/three/aws"
}

module "no-source" { # ERROR: Missing required argument
  version = "1.0.0"
}

module "unknown-argument" {
  source  = "registry.opentofu.org/example/four/aws"
  version = "1.0.0"
  extra   = true # ERROR: Unsupported argument
}
