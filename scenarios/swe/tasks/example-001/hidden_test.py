from minicalc import mean


def test_mean_single_element():
    assert mean([4]) == 4.0


def test_mean_empty():
    assert mean([]) == 0.0
