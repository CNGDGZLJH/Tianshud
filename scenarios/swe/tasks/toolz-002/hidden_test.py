import pytest
from toolz import get


def test_missing_index_raises_without_default():
    with pytest.raises(IndexError):
        get(10, [1, 2])


def test_missing_key_raises_without_default():
    with pytest.raises(KeyError):
        get("z", {"a": 1})


def test_explicit_default_and_list_index():
    assert get(10, [1, 2], default=-1) == -1
    assert get([0, 1], "abc") == ("a", "b")
