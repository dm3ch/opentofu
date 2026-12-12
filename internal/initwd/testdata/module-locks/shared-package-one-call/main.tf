# Fixture for module_locks_test.go. The module source is served by a fake registry in the test.

module "b" {
  source  = "example.com/acme/net/aws"
  version = "1.0.0"
}
