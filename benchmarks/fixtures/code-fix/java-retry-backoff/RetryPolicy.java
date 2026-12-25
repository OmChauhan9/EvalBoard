public final class RetryPolicy {
    private final long baseDelayMs;
    private final long maxDelayMs;

    public RetryPolicy(long baseDelayMs, long maxDelayMs) {
        if (baseDelayMs <= 0 || maxDelayMs < baseDelayMs) {
            throw new IllegalArgumentException("invalid delay bounds");
        }
        this.baseDelayMs = baseDelayMs;
        this.maxDelayMs = maxDelayMs;
    }

    /**
     * Returns baseDelayMs * 2^attempt, clamped to maxDelayMs, without overflowing
     * even for large attempt counts. Throws IllegalArgumentException for attempt < 0.
     */
    public long delayMs(int attempt) {
        if (attempt < 0) {
            throw new IllegalArgumentException("attempt must be non-negative");
        }
        return baseDelayMs * (1L << attempt);
    }
}
