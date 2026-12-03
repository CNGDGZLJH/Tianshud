from humanize import apnumber


def test_non_numeric_string_returned_as_is():
    assert apnumber("foo") == "foo"
    assert apnumber("") == ""


def test_none_and_numbers():
    assert apnumber(None) == "None"
    assert apnumber("7") == "seven"
