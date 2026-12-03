from toolz import merge_with


def test_list_of_dicts():
    assert merge_with(sum, [{1: 1, 2: 2}, {1: 10, 3: 30}]) == {1: 11, 2: 2, 3: 30}


def test_single_dict():
    assert merge_with(sum, {1: 1}) == {1: 1}


def test_separate_dicts():
    assert merge_with(max, {"a": 1}, {"a": 5}) == {"a": 5}
