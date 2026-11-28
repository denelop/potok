package env

import (
	"path"
	"runtime"
	"sync"

	goenv "github.com/caarlos0/env/v11"
	"github.com/joho/godotenv"
	"github.com/ungerik/go-fs"
)

// injects the .env file env variables from the root of the repository
// does NOT override existing/already defined environment variables.
// runs once on the first Parse instead of in init so importing the package has no side effects
var loadDotenv = sync.OnceValue(func() error {
	_, filename, _, ok := runtime.Caller(0)
	if !ok {
		return nil
	}

	dotenv := fs.File(path.Dir(filename)).Join("..", "..", ".env")
	if !dotenv.Exists() {
		return nil
	}

	err := godotenv.Load(dotenv.AbsPath())
	if err != nil {
		return err
	}

	log.Debug("dotenv loaded").
		Str("dotenv", dotenv.AbsPath()).
		Log()
	return nil
})

func Parse(v any) error {
	if err := loadDotenv(); err != nil {
		return err
	}
	return goenv.Parse(v)
}
