terraform {
  required_version = ">= 1.5"
  required_providers {
    scaleway = {
      source  = "scaleway/scaleway"
      version = "~> 2.40"
    }
    http = {
      source  = "hashicorp/http"
      version = "~> 3.4"
    }
  }
}

# Credentials come from the environment: SCW_ACCESS_KEY, SCW_SECRET_KEY,
# SCW_DEFAULT_PROJECT_ID (run.sh exports them from the repository's .env, and
# only the SCW_ lines of it). They are never written to a .tf file, a variable
# or the report.
provider "scaleway" {
  zone   = var.zone
  region = var.region
}
