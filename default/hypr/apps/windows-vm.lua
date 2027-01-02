-- Seamless Windows RemoteApp windows opened via `omarchy-windows-vm app` or
-- `omarchy-windows-vm webapp` set /wm-class:omarchy-win-<slug>. Float and
-- center them like Waydroid apps, and keep the screen awake while fullscreen.
o.window({ class = "^(omarchy-win-.*)$" }, {
  float = true,
  center = true,
  idle_inhibit = "fullscreen",
})

-- FreeRDP spawns an invisible helper window in RemoteApp mode that must not
-- steal focus from the active window.
o.window({ title = "^RemoteApp Marker Window$" }, {
  float = true,
  no_initial_focus = true,
})
