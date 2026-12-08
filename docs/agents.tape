# Records docs/agents.gif: what an AI agent sees from kubemon.
#   make build && vhs docs/agents.tape
# Needs VHS (brew install vhs) and jq. Uses ./bin/kubemon, so the GIF shows this checkout.

Output docs/agents.gif

Set Shell "bash"
Set FontSize 14
Set Width 1000
Set Height 1100
Set Padding 16
Set Theme "Catppuccin Mocha"
Set TypingSpeed 50ms

Hide
Type "export PATH=$PWD/bin:$PATH && clear"
Enter
Show

# 1. Block until the release ends; one compact TOON document comes back.
Type "# an agent waits for the release, then reads one answer"
Enter
Type "kubemon demo -o toon --fail --step 250ms"
Sleep 400ms
Enter
Sleep 8s

Hide
Type "clear"
Enter
Show

# 2. Or watches it in the background: one NDJSON line per change.
Type "# or watches it in the background, one JSON line per change"
Enter
Type "kubemon demo -o events --fail --step 400ms | jq -c 'del(.v,.t,.ctx,.ns,.workload)'"
Sleep 400ms
Enter
Sleep 12s
