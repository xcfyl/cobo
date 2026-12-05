package cfg

import "encoding/json"

type Config struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

func Load(raw []byte) (Config, error) {
	var c Config
	if err := json.Unmarshal(raw, &c); err != nil {
		return Config{}, err
	}
	return c, nil
}
