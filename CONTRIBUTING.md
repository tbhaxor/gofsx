# Contributing to **G**o **F**ile**S**ystem e**X**tended (gofsx)

First of all, Thank you for considering contributing to gofsx!

This project is inspired by [Flysystem (PHP League)](https://flysystem.thephpleague.com) and aims to provide a flexible filesystem abstraction in Go,
while keeping similar API structure.

## Scope

Contributions in the following areas are always welcomed:
* **Bug-fixes** – identify and resolve issues.
* **Documentation** – improve clarity, examples, and guides.
* **Tests** – add more unit tests, integration tests, and edge case coverage.
* **Adapters** – contribute new filesystem/storage adapters.

## Guidelines

Standards are followed to make sure the implementations are consistent and easier for anyone to pickup, anytime!

### Code & Tests

* Any code changes must include or update relevant tests.
* Ensure all tests pass before opening a pull request.
* New adapters should follow existing patterns and include comprehensive test coverage.

### Commit Messages

Follow this format for commits:

```
feat|chore|fix|improve ([component]): short message

(optional but recommended) Longer explanation with rationale.
```

Examples:
- fix (s3): handle missing region configuration
- feat (local): add symlink support
- improve (tests): add error handling cases for adapter

> **Note:** Squash fix-up commits before submitting your PR. Only keep meaningful commits.

### Pull Requests

* Keep pull requests focused and concise.
* Provide a clear description of the change and its motivation.
* Link to any relevant issues.

## Development Setup

1. Fork the repository
2. Clone the repository:
    ```bash
    git clone https://gitlab.com/yourusername/gofsx.git
    cd gofsx
    ```
3. Run tests
    ```bash
    go test ./...
    ```
4. Format code
    ```bash
    go fmt ./...
    ```

## Code of Conduct

By participating in this project, you agree to maintain a respectful and constructive environment.