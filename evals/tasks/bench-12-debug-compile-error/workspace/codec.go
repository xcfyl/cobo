package codec

type Codec interface {
	Encode(v any) ([]byte, error)
}
