from humanize import intcomma


def test_decimal_string_keeps_fraction():
    assert intcomma("1234.5") == "1,234.5"
    assert intcomma("9876543.21") == "9,876,543.21"


def test_integer_string_stays_integer():
    assert intcomma("1000") == "1,000"
    assert intcomma("1234567") == "1,234,567"


def test_numbers_unchanged():
    assert intcomma(1234.5) == "1,234.5"
    assert intcomma(100) == "100"
