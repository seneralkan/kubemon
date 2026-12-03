# Records docs/demo.gif from the TUI of 'kubemon demo'.
#   make build && vhs docs/demo.tape
# Needs VHS (brew install vhs). Uses ./bin/kubemon, so the GIF shows this checkout.

Output docs/demo.gif

Set Shell "bash"
Set FontSize 14
Set Width 1000
Set Height 1120
Set Padding 16
Set Theme "Catppuccin Mocha"
Set TypingSpeed 60ms

Hide
Type "export PATH=$PWD/bin:$PATH && clear"
Enter
Show

Type "kubemon demo"
Sleep 500ms
Enter

# The script runs ~17 steps of 1.5s; hold the final screen for a moment.
Sleep 30s
Type "q"
Sleep 500ms
