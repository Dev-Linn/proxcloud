#!/bin/bash
# Runs in the test container as its user: points every agent at the scripted model at $MODEL_URL and skips the dialogs of
# a first start, each through the setting that the publisher documents or that the dialog itself writes. No agent's
# program is changed. The keys are the word "scripted"; the model reads none.
set -eu
curl -fsS -m 10 --retry 10 --retry-connrefused --retry-delay 1 -o /dev/null "$MODEL_URL/"
git config --global user.name "Test" && git config --global user.email test@example.com
git config --global init.defaultBranch main

# Claude Code: folder trust, and the notice before a run without permission questions. The address and key are in its environment.
mkdir -p ~/.claude
echo '{"skipDangerousModePermissionPrompt": true}' > ~/.claude/settings.json
echo '{"hasCompletedOnboarding": true, "projects": {"/task/work": {"hasTrustDialogAccepted": true}}}' > ~/.claude.json

# Codex: its own sandbox off, as OpenAI documents for a container that is a boundary already.
mkdir -p ~/.codex
cat > ~/.codex/config.toml <<C
model = "fake-model"
model_provider = "scripted"
check_for_update_on_startup = false
approval_policy = "never"
sandbox_mode = "danger-full-access"
[analytics]
enabled = false
[model_providers.scripted]
name = "scripted"
base_url = "$MODEL_URL/v1"
wire_api = "responses"
env_key = "SCRIPTED_KEY"
[projects."/task/work"]
trust_level = "trusted"
C

mkdir -p ~/.config/opencode
cat > ~/.config/opencode/opencode.json <<C
{"\$schema": "https://opencode.ai/config.json", "model": "scripted/fake-model", "autoupdate": false, "share": "disabled",
 "providers": {"scripted": {"package": "@opencode/ai/providers/openai-compatible",
  "settings": {"baseURL": "$MODEL_URL/v1", "apiKey": "scripted"}, "models": {"fake-model": {}}}}}
C
