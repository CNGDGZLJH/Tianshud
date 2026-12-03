import datetime as dt

from humanize import naturalday


def test_default_format_is_month_first():
    assert naturalday(dt.date(2020, 3, 5)) == "Mar 05"
    assert naturalday(dt.datetime(2019, 12, 31, 8, 0)) == "Dec 31"


def test_explicit_format_and_today():
    assert naturalday(dt.date(2020, 3, 5), "%Y-%m-%d") == "2020-03-05"
    assert naturalday(dt.date.today()) == "today"
