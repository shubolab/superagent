module example.com/superagent-consumer

go 1.27.0

require github.com/shubolab/superagent v0.0.0

require go.yaml.in/yaml/v3 v3.0.6 // indirect

replace github.com/shubolab/superagent => ../..
