#!/usr/bin/env bash
# set-github-secrets.sh

source ./.env
printf '%s' "${PUBLIC_REPO_TOKEN:?}" | gh secret set PUBLIC_REPO_TOKEN
