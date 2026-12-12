# This fixture indirectly depends on a github repo at:
#     https://github.com/hashicorp/terraform-aws-module-installer-acctest
# ...and expects its v0.0.1 tag to resolve through registry.opentofu.org to
# the following commit:
#     853d03855b3290a3ca491d4c3a7684572dd42237
# It is used by TestModuleLocks_publicRegistry, which needs TF_ACC=1.

module "acctest" {
  source  = "hashicorp/module-installer-acctest/aws"
  version = "0.0.1"
}
