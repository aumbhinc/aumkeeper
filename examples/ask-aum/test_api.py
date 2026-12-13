from unittest.mock import patch
import io, json, claude


def check():
    with patch.dict("os.environ", ENABLE_CLAUDE="1", ANTHROPIC_API_KEY="fake"), patch(
        "urllib.request.urlopen"
    ) as api:
        for name, n in [
            ("Honey", 2),
            ("Honey", True),
            ("Honey", 0),
            ("Unknown", 1),
            ("Honey", 10000),
        ]:
            data = dict(action="sale", product=name, units=n)
            api.return_value = io.BytesIO(
                json.dumps(
                    dict(
                        stop_reason="end_turn",
                        content=[dict(type="text", text=json.dumps(data))],
                    )
                ).encode()
            )
            try:
                status, out = claude.interpret(
                    dict(request="sell honey", products=["Honey"])
                )
            except ValueError:
                assert n != 2
            else:
                assert n == 2 and status == 200 and out == data


check()
