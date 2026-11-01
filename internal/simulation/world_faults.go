package simulation

// injectFaults rolls the dice for each fault kind once per scheduler step.
//
// Every fault here is something a real deployment does:
//   - disconnect: a laptop closes, a tab sleeps, Wi-Fi drops. The client
//     keeps editing offline; anything in flight in either direction is lost.
//   - reconnect: the client comes back and catches up incrementally from
//     the last server sequence it knew, then resends what is still pending.
//   - partition: a whole group loses the server at once (a network split
//     between them and the server), and stays cut off until it heals.
//
// Each fault is checked only through the end-state invariants in check():
// however the faults interleave, the system must settle on one state that
// loses no operation.
func (w *World) injectFaults() {
	cfg := w.cfg

	if cfg.DisconnectProbability > 0 && w.rng.Float64() < cfg.DisconnectProbability {
		c := w.clients[w.rng.Intn(len(w.clients))]
		if c.conn != nil {
			w.disconnect(c)
			w.stats.Disconnects++
		}
	}

	if cfg.ReconnectProbability > 0 && w.rng.Float64() < cfg.ReconnectProbability {
		c := w.clients[w.rng.Intn(len(w.clients))]
		if c.conn == nil {
			w.connect(c)
			w.stats.Reconnects++
		}
	}

	if cfg.PartitionProbability > 0 && w.rng.Float64() < cfg.PartitionProbability {
		// Cut off a random group of up to half the clients.
		size := 1 + w.rng.Intn(max(1, len(w.clients)/2))
		cut := 0
		for _, i := range w.rng.Perm(len(w.clients))[:size] {
			if c := w.clients[i]; c.conn != nil {
				w.disconnect(c)
				w.stats.Disconnects++
				cut++
			}
		}
		if cut > 0 {
			w.stats.Partitions++
		}
	}

	if cfg.RestartProbability > 0 && w.rng.Float64() < cfg.RestartProbability {
		w.restartServer()
	}

	if cfg.HealProbability > 0 && w.rng.Float64() < cfg.HealProbability {
		for _, c := range w.clients {
			if c.conn == nil {
				w.connect(c)
				w.stats.Reconnects++
			}
		}
	}
}
