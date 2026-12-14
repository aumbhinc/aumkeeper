package assistant

import (
	"reflect"
	"testing"
)

func TestPhotoFields(t *testing.T) {
	got, err := photoFields(`{"name":" Green  Tea ","barcode":"036000291452","price":"2.50","cost":"1","stockQuantity":"30","unit":"a very long invalid unit"}`)
	if err != nil || !reflect.DeepEqual(got, map[string]string{"name": "Green Tea", "barcode": "036000291452", "price": "2.50"}) {
		t.Fatalf("%v %v", got, err)
	}
	got, err = photoFields(`{"barcode":"036000291453","price":"$12"}`)
	if err != nil || len(got) != 0 {
		t.Fatalf("%v %v", got, err)
	}
}
