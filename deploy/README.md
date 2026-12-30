# Mainnet log rotation

Run these commands from the repository root as `tronbuild` on Contabo. The
user needs write access to the log and its directory. The examples assume
`logrotate` is installed at `/usr/sbin/logrotate` and user cron is enabled.

```sh
install -d -m 700 "$HOME/.config/gotron" "$HOME/.local/state/gotron"
install -m 600 deploy/logrotate-gotron-mainnet.conf "$HOME/.config/gotron/mainnet.conf"
/usr/sbin/logrotate --debug --state "$HOME/.local/state/gotron/mainnet.status" "$HOME/.config/gotron/mainnet.conf"
```

After the dry run, add this line once with `crontab -e` for `tronbuild`.

```cron
*/10 * * * * /usr/sbin/logrotate --state "$HOME/.local/state/gotron/mainnet.status" "$HOME/.config/gotron/mainnet.conf"
```

Use one scheduler and one state file for this log. The job checks every ten
minutes and rotates daily or when the log exceeds 200 MiB. It keeps seven
rotations, compressing each on the following rotation. The file can grow
past the threshold between checks. `copytruncate` keeps the writer's file
descriptor open and can lose lines written between copying and truncation.
