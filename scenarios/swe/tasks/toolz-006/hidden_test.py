from toolz import take_nth


def test_starts_from_first_element():
    assert list(take_nth(2, [10, 20, 30, 40, 50])) == [10, 30, 50]
    assert list(take_nth(3, range(10))) == [0, 3, 6, 9]


def test_step_one_keeps_everything():
    assert list(take_nth(1, "abc")) == ["a", "b", "c"]
