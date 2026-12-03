from humanize import apnumber


def test_zero_is_spelled_out():
    assert apnumber(0) == "zero"
    assert apnumber("0") == "zero"


def test_other_values_unchanged():
    assert apnumber(5) == "five"
    assert apnumber(9) == "nine"
    assert apnumber(10) == "10"
    assert apnumber(-1) == "-1"
