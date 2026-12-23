- **The dashboard and the memory watcher now restart themselves after an update.** When they run as
  background services, `sirsi dashboard` and `sirsi hapi watch` notice within about a minute that a new
  version is installed and start again on it. The watcher waits while it has a program paused, and the
  dashboard waits for a command you started there. Ones you started in a terminal keep running.
