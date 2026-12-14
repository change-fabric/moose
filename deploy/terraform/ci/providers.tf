provider "aws" {
  region  = var.region
  profile = var.aws_profile

  # Project is the cost allocation tag the budget filters on, so every resource
  # here (and the CodeBuild minutes billed to the project) counts against it.
  default_tags {
    tags = {
      Project   = var.project_tag
      Component = "remote-ci"
      ManagedBy = "terraform"
    }
  }
}
