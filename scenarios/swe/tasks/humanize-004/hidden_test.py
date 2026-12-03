from humanize import natural_list


def test_three_items():
    assert natural_list(["one", "two", "three"]) == "one, two and three"


def test_four_items():
    assert natural_list([1, 2, 3, 4]) == "1, 2, 3 and 4"


def test_one_and_two_items():
    assert natural_list(["a", "b"]) == "a and b"
    assert natural_list(["a"]) == "a"
