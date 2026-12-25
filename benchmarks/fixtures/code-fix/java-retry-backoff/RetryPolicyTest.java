public final class RetryPolicyTest {
    private static void assertEquals(long want, long got, String label) {
        if (want != got) {
            throw new AssertionError(label + ": want " + want + ", got " + got);
        }
    }

    public static void main(String[] args) {
        RetryPolicy p = new RetryPolicy(100, 1_000);
        assertEquals(100, p.delayMs(0), "attempt 0");
        assertEquals(200, p.delayMs(1), "attempt 1");
        assertEquals(400, p.delayMs(2), "attempt 2");
        assertEquals(800, p.delayMs(3), "attempt 3");
        assertEquals(1_000, p.delayMs(4), "clamped at maxDelayMs");
        assertEquals(1_000, p.delayMs(63), "attempt 63 no overflow");
        assertEquals(1_000, p.delayMs(100), "attempt 100 no overflow");

        try {
            p.delayMs(-1);
            throw new AssertionError("negative attempt did not throw");
        } catch (IllegalArgumentException expected) {
            // ok
        }
        System.out.println("All RetryPolicy tests passed.");
    }
}
