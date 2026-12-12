# Fixture for module_locks_test.go. The module source is served by a fake registry in the test.

module "a" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}

module "b" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}
