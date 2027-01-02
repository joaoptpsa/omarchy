-- Seamless Windows RemoteApp windows opened via `omarchy-windows-vm app` or
-- `omarchy-windows-vm webapp` set /wm-class:omarchy-win-<slug>. Let X11 RAIL
-- own window position and size; forcing center/size in Hyprland offsets and
-- clips the rendered surface.
o.window({ class = "^(omarchy-win-.*)$" }, {
  float = true,
  border_size = 0,
  no_blur = true,
  no_shadow = true,
  no_anim = true,
  decorate = false,
  idle_inhibit = "fullscreen",
})

-- FreeRDP spawns an invisible helper window in RemoteApp mode that must not
-- steal focus from the active window.
o.window({ title = "^RemoteApp Marker Window$" }, {
  float = true,
  no_initial_focus = true,
})
