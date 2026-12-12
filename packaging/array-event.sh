#!/bin/bash
# emhttp invokes the script for the event named by its parent directory.
case "$(basename "$(dirname "$0")")" in
    started) exec /etc/rc.d/rc.unraid-cli start ;;
    stopping_svcs) exec /etc/rc.d/rc.unraid-cli array-stop ;;
    *) exit 1 ;;
esac
