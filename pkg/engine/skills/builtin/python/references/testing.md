# Python Testing Best Practices (`pytest`)

## Declarative Assertions & Parameterization

- **Plain `assert` + `pytest` introspection:** rely on `pytest`'s rich assertion diffs rather than custom assertion wrappers or `unittest` `self.assertEqual` boilerplate.
- **Use `@pytest.mark.parametrize` for case matrices:** pass `ids=[...]` (or `pytest.param(..., id="...")`) so failures identify the exact scenario.
- **Avoid `if`/`else` and `try`/`except` in tests:**
  - Use `with pytest.raises(ValueError, match="..."):` (or `pytest.raises(...)` in a separate test or `contextlib.nullcontext()` in a parameter tuple) instead of `try`/`except`/`if`/`else`.
  - Split fundamentally different behaviors into distinct `def test_<behavior>()` functions rather than branching on flags inside one test.

## Fixtures, Factories & Isolation

- **Fixture factories over duplicated setup:** extract repeated object/state construction into `@pytest.fixture` helpers (or factory fixtures returning `make_user(...)`) in `tests/conftest.py`.
- **Boundary isolation:** use built-in `tmp_path` for files and `monkeypatch` for env/clock/settings; prefer lightweight in-memory fakes or `responses`/`respx` at I/O boundaries over brittle deep `unittest.mock.patch` chains.
- **Property-based tests:** when testing parsers, serializers, or algebraic invariants, consider `hypothesis` (`@given(...)`) alongside concrete boundary examples.
