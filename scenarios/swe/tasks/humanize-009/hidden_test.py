from humanize import clamp


def test_value_equal_to_ceil_not_clamped():
    assert clamp(0.99, format="{:.0%}", ceil=0.99) == "99%"
    assert clamp(5, ceil=5) == "5"


def test_clamping_still_works():
    assert clamp(0.999, format="{:.0%}", ceil=0.99) == ">99%"
    assert clamp(0.0001, floor=0.01) == "<0.01"
    assert clamp(1, floor=1) == "1"
