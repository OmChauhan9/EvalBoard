.PHONY: dashboard demo

dashboard:
	npm ci --prefix web
	npm run build --prefix web

demo: dashboard
	go run ./cmd/evalboard serve --demo --db data/demo.db
