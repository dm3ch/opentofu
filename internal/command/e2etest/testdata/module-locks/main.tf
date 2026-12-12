# A small registry module. The constraint allows two published versions, so that
# a lock file can select a different one than is installed. See TestModuleLocks.
module "acctest" {
  source  = "hashicorp/module-installer-acctest/aws"
  version = ">= 0.0.1, < 0.0.3"
}
