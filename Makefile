.PHONY: dev clean

dev:
	@./run_dev.sh

clean:
	@echo "🧹 Cleaning log files..."
	@rm -f go_backend.log python_client.log
