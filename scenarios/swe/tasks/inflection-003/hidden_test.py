from inflection import pluralize


def test_capitalized_uncountables():
    assert pluralize("Sheep") == "Sheep"
    assert pluralize("Information") == "Information"


def test_regular_words():
    assert pluralize("sheep") == "sheep"
    assert pluralize("post") == "posts"
    assert pluralize("Person") == "People"
