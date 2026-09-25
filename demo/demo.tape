# The README's recording of the demo (demo spec §10, "before a release"):
#   vhs demo/demo.tape
# from the repository root, with docker running and the internet. It records
# a full run; the images are built first, off camera, so that the recording
# starts at the banner rather than at a compile.
Output docs/demo.gif

Set Shell "bash"
Set FontSize 14
Set Width 1200
Set Height 720
Set Padding 16
Set TypingSpeed 40ms

Hide
Type "docker compose -f demo/compose.yaml --profile runner build --quiet && clear"
Enter
Wait@10m /\$ $/
Show

Type "./demo/run.sh"
Sleep 500ms
Enter
# The run ends with the summary's path and the prompt that keeps the
# dashboard up; a slow connection gets its time. Enter then stops the demo.
Wait@30m /Press Enter to stop/
Sleep 8s
Enter
Wait@2m /\$ $/
