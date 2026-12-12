// Package cache defines the boundary for optional cache integrations.
// StableKey uses a versioned encoding of its arguments. Keys from the previous
// delimiter-based encoding are not reused; allow for cold caches on rollout
// and expire or invalidate old persistent entries separately.
package cache
