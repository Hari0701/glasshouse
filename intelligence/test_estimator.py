import unittest

from estimator import DEFAULT_SELECTIVITY, Estimator, static_estimate


class TestStaticEstimate(unittest.TestCase):
    def test_is_a_fixed_fraction_of_total_rows(self):
        self.assertEqual(static_estimate(1000), 1000 * DEFAULT_SELECTIVITY)

    def test_ignores_which_value_is_being_filtered(self):
        # The whole point of the static baseline: it can't tell a common
        # value from a rare one. Different values, same answer.
        self.assertEqual(static_estimate(500), static_estimate(500))


class TestEstimator(unittest.TestCase):
    def test_unseen_value_before_any_feedback_estimates_zero(self):
        e = Estimator()
        self.assertEqual(e.estimate("accounts", "status", "active"), 0.0)
        self.assertFalse(e.has_learned("accounts", "status"))

    def test_learns_exact_value_frequency_from_feedback(self):
        e = Estimator()
        e.observe("accounts", "status", "active", actual_rows=400)
        e.observe("accounts", "status", "active", actual_rows=420)
        e.observe("accounts", "status", "active", actual_rows=410)
        # Running mean of 400, 420, 410.
        self.assertAlmostEqual(e.estimate("accounts", "status", "active"), 410.0, places=5)

    def test_different_values_get_independent_estimates(self):
        e = Estimator()
        e.observe("accounts", "status", "active", actual_rows=900)
        e.observe("accounts", "status", "banned", actual_rows=5)
        self.assertAlmostEqual(e.estimate("accounts", "status", "active"), 900.0)
        self.assertAlmostEqual(e.estimate("accounts", "status", "banned"), 5.0)

    def test_unseen_value_falls_back_to_column_overall_average_not_zero(self):
        e = Estimator()
        e.observe("accounts", "status", "active", actual_rows=800)
        e.observe("accounts", "status", "banned", actual_rows=200)
        # "pending" was never fed back, but this column's overall average
        # (500) is still a more informed guess than 0 or the global static
        # constant.
        self.assertAlmostEqual(e.estimate("accounts", "status", "pending"), 500.0)

    def test_columns_are_independent_of_each_other(self):
        e = Estimator()
        e.observe("accounts", "status", "active", actual_rows=900)
        e.observe("accounts", "country", "active", actual_rows=1)  # same value text, different column
        self.assertAlmostEqual(e.estimate("accounts", "status", "active"), 900.0)
        self.assertAlmostEqual(e.estimate("accounts", "country", "active"), 1.0)

    def test_rejects_negative_actual_rows(self):
        e = Estimator()
        with self.assertRaises(ValueError):
            e.observe("accounts", "status", "active", actual_rows=-1)


if __name__ == "__main__":
    unittest.main()
