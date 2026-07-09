# Test Coverage Audit

## Purpose

This document describes where boilerplate-level tests are worth maintaining.
The goal is to protect reusable product behavior without turning the test suite
into a mirror of implementation details.

## What Deserves Strong Tests

Add robust tests when a regression would affect most products built from this
boilerplate:

- browser authentication and account safety
- CSRF, CORS, cookies, rate limits, and request security boundaries
- API-key authorization and machine access limits
- billing state, entitlements, and provider event handling
- ownership checks for user-owned data
- database transactions, uniqueness, and one-time token consumption
- storage ownership and file safety
- public API response and error contracts

## What Should Stay Light

Keep tests minimal for plain data containers, thin command wrappers, simple
framework wiring, provider SDK adapters with no meaningful local behavior, and
product-specific behavior that downstream apps are expected to change.

## Testing Style

Start each test from a bug hypothesis: account takeover, ownership leak,
incorrect entitlement, duplicate provider event, unsafe cookie, invalid state
transition, or contract drift. Prefer the smallest test that can catch that
failure.

Use fakes for external providers. Do not require live payment, email, storage,
or network credentials for normal test runs.

## Priority

Test the request security boundary first, then public API contracts, then
business workflows, then persistence and provider integration behavior. Generated
contract tooling should be tested enough to prevent silent drift, but narrative
docs should stay product-focused and short.
