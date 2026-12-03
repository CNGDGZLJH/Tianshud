from toolz import topk


def test_index_key():
    assert topk(1, [(1, "a"), (3, "b"), (2, "c")], key=0) == ((3, "b"),)


def test_callable_key():
    assert topk(2, ["Alice", "Bob", "Charlie", "Dan"], key=len) == ("Charlie", "Alice")


def test_no_key():
    assert topk(2, [1, 100, 10, 1000]) == (1000, 100)
