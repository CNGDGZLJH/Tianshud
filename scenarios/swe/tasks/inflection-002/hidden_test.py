from inflection import underscore


def test_digit_before_capital():
    assert underscore("Area51Controller") == "area51_controller"
    assert underscore("Html5Parser") == "html5_parser"


def test_letters_only():
    assert underscore("DeviceType") == "device_type"
    assert underscore("SpecialGuest") == "special_guest"
