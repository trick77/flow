I stopped: two fixes for the same defect failed. The reconnect test still loses the last frame about once in ten runs.

- **First try:** a larger buffer, no change.
- **Second try:** replay from the last sequence number; the frame then arrives twice.

The other three units are committed on the branch, nothing is pushed.
